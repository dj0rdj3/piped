package update

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const imageRepository = "ghcr.io/dj0rdj3/piped"

var containerNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
var containerIDPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

type engineError int

func (e engineError) Error() string { return fmt.Sprintf("Docker returned HTTP %d", e) }

type containerInfo struct {
	ID              string                     `json:"Id"`
	Name            string                     `json:"Name"`
	Image           string                     `json:"Image"`
	Config          map[string]json.RawMessage `json:"Config"`
	HostConfig      map[string]json.RawMessage `json:"HostConfig"`
	Mounts          []containerMount           `json:"Mounts"`
	NetworkSettings struct {
		Networks map[string]map[string]json.RawMessage `json:"Networks"`
		Ports    map[string][]containerPortBinding     `json:"Ports"`
	} `json:"NetworkSettings"`
	State struct {
		Running   bool   `json:"Running"`
		Status    string `json:"Status"`
		ExitCode  int    `json:"ExitCode"`
		StartedAt string `json:"StartedAt"`
		Health    struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
}

type containerPortBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

type containerMount struct {
	Type        string `json:"Type"`
	Source      string `json:"Source"`
	Destination string `json:"Destination"`
	Name        string `json:"Name"`
	RW          bool   `json:"RW"`
}

type DockerOptions struct {
	Container        string
	Directory        string
	StateDirectory   string
	Socket           string
	ComposeDirectory string
	Companion        string
	Handoff          string
}

type dockerJournal struct {
	Old        string                                `json:"old"`
	Nonce      string                                `json:"nonce"`
	Networks   map[string]map[string]json.RawMessage `json:"networks"`
	Companion  *companionChange                      `json:"companion,omitempty"`
	Compose    *composeChange                        `json:"compose,omitempty"`
	Checkpoint *containerCheckpoint                  `json:"checkpoint,omitempty"`
}

type dockerDeployment struct {
	prepared         bool
	options          DockerOptions
	name             string
	client           *http.Client
	pending          string
	journal          dockerJournal
	old              containerInfo
	image            string
	apiVersion       string
	composeDirectory string
}

// DockerUpdater is the same Piped executable running beside the application.
// Only this operator-started mode can access the explicitly selected engine.
func DockerUpdater(ctx context.Context, options DockerOptions) error {
	name, directory, stateDirectory, socket, composeDirectory := options.Container, options.Directory, options.StateDirectory, options.Socket, options.ComposeDirectory
	if options.Companion != "" && (!containerNamePattern.MatchString(options.Companion) || options.Companion == name || !filepath.IsAbs(stateDirectory) || !filepath.IsAbs(directory)) {
		return errors.New("companion updates require a distinct container name and absolute recovery directory")
	}
	if options.Handoff != "" && (options.Companion == "" || !nonceValid(options.Handoff)) {
		return errors.New("invalid companion handoff options")
	}
	if !containerNamePattern.MatchString(name) {
		return errors.New("invalid Piped container name")
	}
	if !filepath.IsAbs(socket) {
		return errors.New("Docker socket must be an absolute local path")
	}
	if composeDirectory != "" {
		root, err := composeRoot(composeDirectory)
		if err != nil {
			return err
		}
		_ = root.Close() // This read-only validation handle has no pending writes; Unix Root.Close returns nil.
	}
	if err := os.MkdirAll(stateDirectory, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(stateDirectory)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("updater recovery directory must be private (0700)")
	}
	target := &dockerDeployment{options: options, name: name, composeDirectory: composeDirectory, pending: filepath.Join(stateDirectory, "update.json"), client: &http.Client{
		Timeout: 5 * time.Minute,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	if options.Handoff != "" {
		return target.runHandoff(ctx)
	}
	agent := newAgent(target, directory)
	return agent.serveTarget(ctx, directory, func() error {
		if err := target.negotiate(ctx); err != nil {
			return err
		}
		if options.Companion != "" {
			if err := target.configureCompanionAgent(ctx, agent); err != nil {
				return err
			}
		}
		data, err := os.ReadFile(target.pending) // #nosec G304 -- Fixed updater journal in the verified private data directory.
		if err == nil {
			if err := json.Unmarshal(data, &target.journal); err != nil {
				return err
			}
			nonce, decodeErr := hex.DecodeString(target.journal.Nonce)
			if !containerIDPattern.MatchString(target.journal.Old) || decodeErr != nil || len(nonce) != 16 {
				return errors.New("invalid update recovery journal")
			}
			if err := target.validateComposeRecovery(); err != nil {
				return err
			}
			if err := target.validateCompanionRecovery(); err != nil {
				return err
			}
			if target.journal.Companion != nil && target.journal.Companion.Authorized {
				return target.followHandoff(ctx, agent)
			}
			if target.journal.Companion == nil {
				committed, err := target.resumeCheckpointCommit(ctx)
				if err != nil {
					return fmt.Errorf("finish committed container update: %w", err)
				}
				if committed {
					agent.status.Current = target.journal.Checkpoint.Target.Version
					agent.progress("complete", "Completed cleanup for the committed update.")
					return nil
				}
			}
			if err := target.cleanupCandidate(ctx); err != nil {
				return err
			}
			if err := target.Rollback(ctx); err != nil {
				return fmt.Errorf("recover interrupted container update: %w", err)
			}
			agent.progress("rolled_back", "Recovered the previous container after an interrupted update.")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		// Observe completion after reading the active journal: the worker can
		// retire it while this companion is starting.
		if options.Companion != "" {
			if err := target.resumeCompletedHandoff(ctx, agent); err != nil {
				return err
			}
		}
		_, err = target.Current(ctx)
		return err
	})
}

func (d *dockerDeployment) request(ctx context.Context, method, path string, body any) ([]byte, error) {
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		input = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+d.apiVersion+path, input) // #nosec G704 -- The authority is literal; the production transport ignores URL addresses and dials only the operator's local Unix socket. Redirects are disabled.
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := d.client.Do(req) // #nosec G704 -- The production client can only reach the configured local Docker Unix socket, never a URL-selected network destination.
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, engineError(response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 16<<20+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 16<<20 {
		return nil, errors.New("Docker response exceeds size limit")
	}
	return data, nil
}

func (d *dockerDeployment) negotiate(ctx context.Context) error {
	data, err := d.request(ctx, http.MethodGet, "/version", nil)
	if err != nil {
		return err
	}
	var version struct {
		API string `json:"ApiVersion"`
	}
	if err := json.Unmarshal(data, &version); err != nil {
		return err
	}
	if !regexp.MustCompile(`^1\.[0-9]{2,3}$`).MatchString(version.API) {
		return errors.New("invalid Docker API version")
	}
	d.apiVersion = "/v" + version.API
	return nil
}

func (d *dockerDeployment) inspect(ctx context.Context, name string) (containerInfo, error) {
	data, err := d.request(ctx, http.MethodGet, "/containers/"+url.PathEscape(name)+"/json", nil)
	if err != nil {
		return containerInfo{}, err
	}
	var info containerInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return info, err
	}
	if !containerIDPattern.MatchString(info.ID) {
		return info, errors.New("invalid Docker container identity")
	}
	return info, nil
}

func (d *dockerDeployment) metadataFor(ctx context.Context, container string) (Metadata, error) {
	data, err := d.request(ctx, http.MethodGet, "/containers/"+url.PathEscape(container)+"/archive?path=/.piped-version.json", nil)
	if err != nil {
		return Metadata{}, err
	}
	archive := tar.NewReader(bytes.NewReader(data))
	header, err := archive.Next()
	if err != nil || header.Size > 4096 || header.Typeflag != tar.TypeReg {
		return Metadata{}, errors.New("invalid image update metadata")
	}
	data, err = io.ReadAll(archive)
	if err != nil {
		return Metadata{}, err
	}
	var metadata Metadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return Metadata{}, err
	}
	return metadata, metadata.validate()
}

func (d *dockerDeployment) Current(ctx context.Context) (Metadata, error) {
	return d.metadataFor(ctx, d.name)
}

func (d *dockerDeployment) Prepare(ctx context.Context, release Release, current Metadata) (result error) {
	if _, err := os.Lstat(d.pending); !errors.Is(err, os.ErrNotExist) {
		return errors.New("container update recovery is pending; restart the updater before updating")
	}
	if _, err := parseVersion(release.Version); err != nil {
		return err
	}
	manifest, err := releaseProof(ctx, release.Version)
	if err != nil {
		return err
	}
	old, err := d.inspect(ctx, d.name)
	if err != nil {
		return err
	}
	var autoRemove bool
	if err := json.Unmarshal(old.HostConfig["AutoRemove"], &autoRemove); err != nil || autoRemove {
		return errors.New("updates require a persistent container without --rm")
	}
	if err := requireStablePorts(old); err != nil {
		return err
	}
	d.old = old
	if _, err := preservedHostConfig(old); err != nil {
		return err
	}
	if _, err := d.execMaintenance(ctx, old.ID, "update-checkpoint", "--action", "preflight"); err != nil {
		return errors.New("checkpoint storage preflight failed; check database access, plugin files and free capacity")
	}
	nonce := make([]byte, 16)
	// Go's crypto/rand.Read fills the buffer or terminates; it cannot return an error.
	_, _ = rand.Read(nonce)
	d.journal = dockerJournal{Old: old.ID, Nonce: hex.EncodeToString(nonce), Networks: networkEndpoints(old), Checkpoint: &containerCheckpoint{Source: current, Target: Metadata{Version: release.Version, Schema: manifest.Schema}}}
	if err := d.prepareCompanion(ctx, release, current); err != nil {
		return err
	}
	if err := d.prepareCompose(ctx, old); err != nil {
		return err
	}
	// Strings and RawMessages from the successfully decoded inspect response encode safely.
	journal, _ := json.Marshal(d.journal)
	if err := writeExclusive(d.pending, journal, 0600); err != nil {
		return err
	}
	candidateRequested := false
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if candidateRequested {
			if err := d.cleanupCandidate(cleanup); err != nil {
				result = errors.Join(result, err)
				return
			}
		}
		if result != nil {
			result = errors.Join(result, removeJournal(d.pending))
			if _, err := os.Lstat(d.pending); errors.Is(err, os.ErrNotExist) {
				d.collectImages(cleanup)
			}
		}
		d.prepared = result == nil
	}()
	existingImages := d.imageInventory(ctx)
	// Pull the authenticated index digest, then pin create to its local image ID.
	image := manifest.Image
	stream, err := d.request(ctx, http.MethodPost, "/images/create?fromImage="+url.QueryEscape(image), nil)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(stream))
	for decoder.More() {
		var event struct {
			Error string `json:"error"`
		}
		if err := decoder.Decode(&event); err != nil {
			return err
		}
		if event.Error != "" {
			return errors.New("Docker image pull failed")
		}
	}
	data, err := d.request(ctx, http.MethodGet, "/images/"+url.PathEscape(image)+"/json", nil)
	if err != nil {
		return err
	}
	var imageInfo struct {
		ID          string   `json:"Id"`
		RepoDigests []string `json:"RepoDigests"`
	}
	if err := json.Unmarshal(data, &imageInfo); err != nil {
		return err
	}
	if !strings.HasPrefix(imageInfo.ID, "sha256:") || !containerIDPattern.MatchString(strings.TrimPrefix(imageInfo.ID, "sha256:")) {
		return errors.New("invalid Docker image identity")
	}
	if !slices.Contains(imageInfo.RepoDigests, image) {
		return errors.New("Docker image differs from authenticated release digest")
	}
	d.image = imageInfo.ID
	d.journal.Checkpoint.Image = d.image
	if err := d.rememberImage(release, image, existingImages); err != nil {
		return err
	}
	candidateRequested = true
	_, err = d.request(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(d.candidateName()), map[string]any{"Image": d.image, "NetworkDisabled": true, "Labels": map[string]string{"io.piped.update.preflight": d.journal.Nonce}, "HostConfig": map[string]any{"NetworkMode": "none", "ReadonlyRootfs": true, "CapDrop": []string{"ALL"}}})
	if err != nil {
		return err
	}
	metadata, err := d.metadataFor(ctx, d.candidateName())
	if err != nil {
		return err
	}
	if metadata.Version != release.Version {
		return errors.New("image version does not match the selected update")
	}
	if metadata.Schema != manifest.Schema {
		return errors.New("candidate image schema differs from its authenticated release")
	}
	if d.journal.Compose != nil {
		d.journal.Compose.After = d.journal.Compose.document(image)
	}
	return d.saveJournal()
}

func (d *dockerDeployment) candidateName() string { return "piped-update-check-" + d.journal.Nonce }

func (d *dockerDeployment) Abort(ctx context.Context) error {
	if !d.prepared {
		return nil
	}
	var actual dockerJournal
	if err := readUpdateState(filepath.Dir(d.pending), filepath.Base(d.pending), &actual); err != nil {
		return err
	}
	expected, _ := json.Marshal(d.journal)
	encoded, _ := json.Marshal(actual)
	if !bytes.Equal(expected, encoded) || actual.Companion != nil && (actual.Companion.Authorized || actual.Companion.Phase != "prepared" || actual.Companion.Worker != "") {
		return errors.New("prepared container update changed; retaining recovery state")
	}
	current, err := d.inspect(ctx, d.name)
	if err != nil {
		return err
	}
	if current.ID != d.journal.Old || current.Image != d.old.Image || !current.State.Running {
		return errors.New("prepared application changed; retaining recovery state")
	}
	if d.journal.Compose != nil {
		if err := d.composeState(d.journal.Compose.Before, false, false); err != nil {
			return err
		}
	}
	if err := d.cleanupCandidate(ctx); err != nil {
		return err
	}
	if err := removeJournal(d.pending); err != nil {
		return err
	}
	d.prepared = false
	d.collectImages(ctx)
	return nil
}

func (d *dockerDeployment) cleanupCandidate(ctx context.Context) error {
	_, err := d.request(ctx, http.MethodDelete, "/containers/"+d.candidateName()+"?v=true", nil)
	var status engineError
	if errors.As(err, &status) && status == http.StatusNotFound {
		return nil
	}
	return err
}

func (d *dockerDeployment) Stop(ctx context.Context) error {
	if d.journal.Compose != nil {
		if err := d.composeState(d.journal.Compose.Before, false, false); err != nil {
			return err
		}
	}
	_, err := d.request(ctx, http.MethodPost, "/containers/"+d.old.ID+"/stop?t=45", nil)
	return err
}

func (d *dockerDeployment) Replace(ctx context.Context) error {
	if d.journal.Compose != nil {
		if err := d.composeState(d.journal.Compose.After, true, false); err != nil {
			return err
		}
	}
	for name := range d.journal.Networks {
		if name == "host" || name == "none" {
			continue
		}
		if d.journal.Checkpoint != nil && d.journal.Checkpoint.Detached {
			continue // Offline maintenance already released these endpoints.
		}
		if _, err := d.request(ctx, http.MethodPost, "/networks/"+url.PathEscape(name)+"/disconnect", map[string]any{"Container": d.old.ID}); err != nil {
			return err
		}
	}
	_, err := d.request(ctx, http.MethodPost, "/containers/"+d.old.ID+"/rename?name="+url.QueryEscape(d.name+"-previous-"+d.old.ID[:12]), nil)
	if err != nil {
		return err
	}
	config := map[string]any{}
	for key, value := range d.old.Config {
		config[key] = value
	}
	config["Image"] = d.image
	host, err := preservedHostConfig(d.old)
	if err != nil {
		return err
	}
	config["HostConfig"] = host
	labels := map[string]string{}
	if raw, ok := d.old.Config["Labels"]; ok {
		if err := json.Unmarshal(raw, &labels); err != nil {
			return err
		}
	}
	if labels == nil {
		labels = map[string]string{}
	}
	labels["io.piped.update"] = d.journal.Nonce
	config["Labels"] = labels
	config["Healthcheck"] = map[string]any{"Test": []string{"CMD", "/usr/local/bin/piped", "healthcheck"}, "Interval": int64(2 * time.Second), "Timeout": int64(3 * time.Second), "Retries": 30}
	if len(d.journal.Networks) > 0 {
		config["NetworkingConfig"] = map[string]any{"EndpointsConfig": d.journal.Networks}
	}
	_, err = d.request(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(d.name), config)
	return err
}

func requireStablePorts(info containerInfo) error {
	var configured map[string][]containerPortBinding
	if raw := info.HostConfig["PortBindings"]; raw != nil {
		if err := json.Unmarshal(raw, &configured); err != nil {
			return err
		}
	}
	for port, bindings := range info.NetworkSettings.Ports {
		for _, binding := range bindings {
			stable := false
			for _, request := range configured[port] {
				if request.HostPort != "" && request.HostPort != "0" && request.HostPort == binding.HostPort && (request.HostIP == "" || request.HostIP == binding.HostIP) {
					stable = true
				}
			}
			if !stable {
				return errors.New("automatic updates require fixed published host ports so rollback preserves the UI address")
			}
		}
	}
	return nil
}

// Docker retains empty/zero requested host ports in HostConfig after allocating
// their real values. Reusing those requests would silently move the UI's address.
func preservedHostConfig(info containerInfo) (map[string]json.RawMessage, error) {
	host := map[string]json.RawMessage{}
	for key, value := range info.HostConfig {
		host[key] = value
	}
	if err := preserveContainerVolumes(info, host); err != nil {
		return nil, err
	}
	if len(info.NetworkSettings.Ports) > 0 {
		// Preserve the effective published addresses, including IPv4/IPv6 bindings
		// created by publish-all, instead of asking Docker to allocate ports again.
		encoded, _ := json.Marshal(info.NetworkSettings.Ports)
		host["PortBindings"] = encoded
		host["PublishAllPorts"] = json.RawMessage(`false`)
	}
	return host, nil
}

func networkEndpoints(info containerInfo) map[string]map[string]json.RawMessage {
	endpoints := map[string]map[string]json.RawMessage{}
	for name, endpoint := range info.NetworkSettings.Networks {
		if name == "host" || name == "none" {
			continue
		}
		preserved := map[string]json.RawMessage{}
		for _, key := range []string{"IPAMConfig", "Links", "Aliases", "DriverOpts"} {
			if value, ok := endpoint[key]; ok {
				preserved[key] = value
			}
		}
		endpoints[name] = preserved
	}
	return endpoints
}

func (d *dockerDeployment) Start(ctx context.Context) error {
	if d.journal.Checkpoint != nil && d.journal.Checkpoint.ID != "" {
		application, err := d.inspect(ctx, d.name)
		if err != nil {
			return err
		}
		if _, err := d.containerCheckpointStatus(ctx, application); err != nil {
			return err
		}
	}
	_, err := d.request(ctx, http.MethodPost, "/containers/"+url.PathEscape(d.name)+"/start", nil)
	return err
}

func (d *dockerDeployment) Healthy(ctx context.Context, version string) error {
	if err := d.waitHealthy(ctx, 75*time.Second); err != nil {
		return err
	}
	if d.journal.Compose != nil {
		if err := d.composeState(d.journal.Compose.After, false, false); err != nil {
			return err
		}
	}
	if d.journal.Companion != nil {
		return d.beginHandoff(ctx)
	}
	if err := d.commitContainerCheckpoint(ctx, version); err != nil {
		return err
	}
	// Commit before deleting the stopped backup. A crash before commit rolls back.
	if err := removeJournal(d.pending); err != nil {
		return err
	}
	if _, err := d.request(ctx, http.MethodDelete, "/containers/"+d.journal.Old, nil); err != nil {
		slog.Warn("updated successfully but could not remove the stopped previous container", "error", err)
	}
	d.collectImages(ctx)
	return nil
}

func (d *dockerDeployment) Rollback(ctx context.Context) error {
	if d.journal.Companion != nil {
		return d.rollbackHandoff(ctx, false)
	}
	if err := d.rollbackApplication(ctx); err != nil {
		return err
	}
	if d.journal.Checkpoint != nil {
		if err := d.commitContainerCheckpoint(ctx, d.journal.Checkpoint.Source.Version); err != nil {
			return err
		}
	}
	if err := removeJournal(d.pending); err != nil {
		return err
	}
	d.collectImages(ctx)
	return nil
}

func (d *dockerDeployment) rollbackApplication(ctx context.Context) error {
	old, err := d.inspect(ctx, d.journal.Old)
	if err != nil {
		return err
	}
	oldName := strings.TrimPrefix(old.Name, "/")
	if oldName != d.name && oldName != d.name+"-previous-"+old.ID[:12] {
		return errors.New("recovery journal does not identify the configured Piped container")
	}
	identity, err := d.composeIdentity(old)
	if err != nil {
		return err
	}
	if d.journal.Compose != nil && (identity == nil || identity.Project != d.journal.Compose.Project || identity.Service != d.journal.Compose.Service) {
		return errors.New("Compose recovery does not match the retained application")
	}
	if err := d.beginContainerRollback(ctx, old); err != nil {
		return err
	}
	replacement := ""
	if oldName != d.name {
		current, err := d.inspect(ctx, d.name)
		if err != nil {
			var status engineError
			if !errors.As(err, &status) || status != http.StatusNotFound {
				return err
			}
		} else {
			var labels map[string]string
			if err := json.Unmarshal(current.Config["Labels"], &labels); err != nil {
				return err
			}
			if labels["io.piped.update"] != d.journal.Nonce {
				return errors.New("refusing to replace an unrelated container during recovery")
			}
			replacement = current.ID
		}
	}
	if d.journal.Compose != nil {
		if err := d.composeState(d.journal.Compose.Rollback, true, true); err != nil {
			return err
		}
	}
	if replacement != "" {
		if _, err := d.request(ctx, http.MethodDelete, "/containers/"+replacement+"?force=true", nil); err != nil {
			return err
		}
	}
	if err := d.restoreContainerCheckpoint(ctx, old); err != nil {
		return err
	}
	if d.journal.Checkpoint != nil && d.journal.Checkpoint.BackingUp {
		old, err = d.inspect(ctx, old.ID)
		if err != nil {
			return err
		}
	}
	if oldName != d.name {
		if _, err := d.request(ctx, http.MethodPost, "/containers/"+old.ID+"/rename?name="+url.QueryEscape(d.name), nil); err != nil {
			return err
		}
	}

	if !old.State.Running {
		for name, endpoint := range d.journal.Networks {
			if name == "host" || name == "none" || old.NetworkSettings.Networks[name] != nil {
				continue
			}
			if _, err := d.request(ctx, http.MethodPost, "/networks/"+url.PathEscape(name)+"/connect", map[string]any{"Container": old.ID, "EndpointConfig": endpoint}); err != nil {
				return err
			}
		}
		if err := d.Start(ctx); err != nil {
			return err
		}
	}
	if err := d.waitHealthy(ctx, 60*time.Second); err != nil {
		return err
	}
	if d.journal.Checkpoint != nil && d.journal.Checkpoint.ID != "" {
		if err := d.waitCheckpointReadiness(ctx, old.ID); err != nil {
			return err
		}
	}
	return nil
}

func (d *dockerDeployment) waitHealthy(ctx context.Context, timeout time.Duration) error {
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return waitReady(bounded, func() bool {
		info, err := d.inspect(bounded, d.name)
		return err == nil && info.State.Running && info.State.Health.Status == "healthy"
	})
}

func (d *dockerDeployment) Close() error { return nil }
