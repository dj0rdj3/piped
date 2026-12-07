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
	NetworkSettings struct {
		Networks map[string]map[string]json.RawMessage `json:"Networks"`
	} `json:"NetworkSettings"`
	State struct {
		Running bool `json:"Running"`
		Health  struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
}

type dockerJournal struct {
	Old      string                                `json:"old"`
	Nonce    string                                `json:"nonce"`
	Networks map[string]map[string]json.RawMessage `json:"networks"`
}

type dockerDeployment struct {
	name       string
	client     *http.Client
	pending    string
	journal    dockerJournal
	old        containerInfo
	image      string
	apiVersion string
}

// DockerUpdater is the same Piped executable running beside the application.
// Only this operator-started mode can access the explicitly selected engine.
func DockerUpdater(ctx context.Context, name, directory, stateDirectory, socket string) error {
	if !containerNamePattern.MatchString(name) {
		return errors.New("invalid Piped container name")
	}
	if !filepath.IsAbs(socket) {
		return errors.New("Docker socket must be an absolute local path")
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
	target := &dockerDeployment{name: name, pending: filepath.Join(stateDirectory, "update.json"), client: &http.Client{
		Timeout: 5 * time.Minute,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	agent := newAgent(target, directory)
	return agent.serveTarget(ctx, directory, func() error {
		if err := target.negotiate(ctx); err != nil {
			return err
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
	var metadata Metadata
	if err := json.NewDecoder(io.LimitReader(archive, 4096)).Decode(&metadata); err != nil {
		return Metadata{}, err
	}
	return metadata, metadata.validate()
}

func (d *dockerDeployment) Current(ctx context.Context) (Metadata, error) {
	return d.metadataFor(ctx, d.name)
}

func (d *dockerDeployment) Prepare(ctx context.Context, release Release, current Metadata) (result error) {
	if _, err := parseVersion(release.Version); err != nil {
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
	d.old = old
	nonce := make([]byte, 16)
	// Go's crypto/rand.Read fills the buffer or terminates; it cannot return an error.
	_, _ = rand.Read(nonce)
	d.journal = dockerJournal{Old: old.ID, Nonce: hex.EncodeToString(nonce), Networks: networkEndpoints(old)}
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
		}
	}()
	// Pull the immutable version tag, then use its exact local image ID for create.
	image := imageRepository + ":" + release.Version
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
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(data, &imageInfo); err != nil {
		return err
	}
	if !strings.HasPrefix(imageInfo.ID, "sha256:") || !containerIDPattern.MatchString(strings.TrimPrefix(imageInfo.ID, "sha256:")) {
		return errors.New("invalid Docker image identity")
	}
	d.image = imageInfo.ID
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
	if metadata.Schema != current.Schema {
		return ErrManualUpgrade
	}
	return nil
}

func (d *dockerDeployment) candidateName() string { return "piped-update-check-" + d.journal.Nonce }

func (d *dockerDeployment) cleanupCandidate(ctx context.Context) error {
	_, err := d.request(ctx, http.MethodDelete, "/containers/"+d.candidateName()+"?v=true", nil)
	var status engineError
	if errors.As(err, &status) && status == http.StatusNotFound {
		return nil
	}
	return err
}

func (d *dockerDeployment) Stop(ctx context.Context) error {
	_, err := d.request(ctx, http.MethodPost, "/containers/"+d.old.ID+"/stop?t=45", nil)
	return err
}

func (d *dockerDeployment) Replace(ctx context.Context) error {
	for name := range d.journal.Networks {
		if name == "host" || name == "none" {
			continue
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
	config["HostConfig"] = d.old.HostConfig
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
	_, err := d.request(ctx, http.MethodPost, "/containers/"+url.PathEscape(d.name)+"/start", nil)
	return err
}

func (d *dockerDeployment) Healthy(ctx context.Context, _ string) error {
	if err := d.waitHealthy(ctx, 75*time.Second); err != nil {
		return err
	}
	// Commit before deleting the stopped backup. A crash before commit rolls back.
	if err := removeJournal(d.pending); err != nil {
		return err
	}
	if _, err := d.request(ctx, http.MethodDelete, "/containers/"+d.journal.Old, nil); err != nil {
		slog.Warn("updated successfully but could not remove the stopped previous container", "error", err)
	}
	return nil
}

func (d *dockerDeployment) Rollback(ctx context.Context) error {
	old, err := d.inspect(ctx, d.journal.Old)
	if err != nil {
		return err
	}
	oldName := strings.TrimPrefix(old.Name, "/")
	if oldName != d.name && oldName != d.name+"-previous-"+old.ID[:12] {
		return errors.New("recovery journal does not identify the configured Piped container")
	}
	if strings.TrimPrefix(old.Name, "/") != d.name {
		current, err := d.inspect(ctx, d.name)
		if err == nil {
			var labels map[string]string
			if err := json.Unmarshal(current.Config["Labels"], &labels); err != nil {
				return err
			}
			if labels["io.piped.update"] != d.journal.Nonce {
				return errors.New("refusing to replace an unrelated container during recovery")
			}
			if _, err := d.request(ctx, http.MethodDelete, "/containers/"+current.ID+"?force=true", nil); err != nil {
				return err
			}
		}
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
	return removeJournal(d.pending)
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
