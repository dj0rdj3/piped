package update

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

var errHandoff = errors.New("companion handoff owns update completion")

const progressName = ".piped-update-progress.json"

type companionChange struct {
	Authorized     bool                                  `json:"authorized"`
	CurrentVersion string                                `json:"current_version"`
	Name           string                                `json:"name"`
	Old            string                                `json:"old"`
	OldImage       string                                `json:"old_image"`
	OldVersion     string                                `json:"old_version"`
	Image          string                                `json:"image"`
	Version        string                                `json:"version"`
	Worker         string                                `json:"worker"`
	Replacement    string                                `json:"replacement"`
	Phase          string                                `json:"phase"`
	Networks       map[string]map[string]json.RawMessage `json:"networks"`
}

type handoffReady struct {
	Nonce     string `json:"nonce"`
	Container string `json:"container"`
	Version   string `json:"version"`
}

type handoffResult struct {
	Worker        string `json:"worker"`
	WorkerImage   string `json:"worker_image"`
	Nonce         string `json:"nonce"`
	HelperVersion string `json:"helper_version"`
	Status        Status `json:"status"`
}

func nonceValid(value string) bool {
	data, err := hex.DecodeString(value)
	return err == nil && len(data) == 16 && value == strings.ToLower(value)
}

func readUpdateState(directory, name string, value any) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 16<<20 {
		return errors.New("update state must be a bounded private regular file")
	}
	file, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		return errors.New("update state changed while opening")
	}
	decoder := json.NewDecoder(io.LimitReader(file, 16<<20+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("unexpected update state contents")
	}
	return nil
}

func writeUpdateState(directory, name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	return atomicState(root, name, data)
}

func (d *dockerDeployment) prepareCompanion(ctx context.Context, release Release, current Metadata) error {
	if d.options.Companion == "" {
		return nil
	}
	info, err := d.inspect(ctx, d.options.Companion)
	if err != nil {
		return err
	}
	if _, err := preservedHostConfig(info); err != nil {
		return err
	}
	if strings.TrimPrefix(info.Name, "/") != d.options.Companion || !info.State.Running || info.ID == d.old.ID {
		return errors.New("configured updater companion is not running independently")
	}
	if err := requireStablePorts(info); err != nil {
		return err
	}
	if err := d.companionStorage(info); err != nil {
		return err
	}
	var remove bool
	if err := json.Unmarshal(info.HostConfig["AutoRemove"], &remove); err != nil || remove {
		return errors.New("companion updates require a persistent container")
	}
	if _, err := d.imageDigest(ctx, info.Image); err != nil {
		return err
	}
	metadata, err := d.metadataFor(ctx, info.ID)
	if err != nil {
		return err
	}
	if metadata.Schema != current.Schema {
		return errors.New("installed application and companion schemas do not match")
	}
	if d.composeDirectory != "" {
		var labels map[string]string
		if err := json.Unmarshal(info.Config["Labels"], &labels); err != nil {
			return err
		}
		var appLabels map[string]string
		if err := json.Unmarshal(d.old.Config["Labels"], &appLabels); err != nil {
			return err
		}
		if labels["com.docker.compose.project"] != appLabels["com.docker.compose.project"] || labels["com.docker.compose.service"] != composeUpdaterService || labels["com.docker.compose.project.working_dir"] != filepath.Clean(d.composeDirectory) || labels["com.docker.compose.container-number"] != "1" || !strings.EqualFold(labels["com.docker.compose.oneoff"], "false") {
			return errors.New("updater companion does not belong to the application Compose project")
		}
	}
	d.journal.Companion = &companionChange{Name: d.options.Companion, Old: info.ID, OldImage: info.Image, OldVersion: metadata.Version, CurrentVersion: current.Version, Version: release.Version, Phase: "prepared", Networks: networkEndpoints(info)}
	return nil
}

// Recovery must survive replacing the helper and remain outside application
// mounts. Resolve the helper's container path to its host bind source first.
func (d *dockerDeployment) companionStorage(helper containerInfo) error {
	state, depth := "", 0
	for _, mount := range helper.Mounts {
		if mount.Type != "bind" || !filepath.IsAbs(mount.Source) || !filepath.IsAbs(mount.Destination) {
			continue
		}
		relative, err := filepath.Rel(filepath.Clean(mount.Destination), filepath.Dir(d.pending))
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && len(filepath.Clean(mount.Destination)) > depth {
			state, depth = filepath.Join(mount.Source, relative), len(filepath.Clean(mount.Destination))
		}
	}
	if state == "" {
		return errors.New("companion self updates require bind-mounted persistent recovery state")
	}
	for _, mount := range d.old.Mounts {
		if mount.Source == "" {
			continue
		}
		relative, err := filepath.Rel(filepath.Clean(mount.Source), state)
		if err != nil || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return errors.New("companion recovery state must not be mounted into the application")
		}
	}
	return nil
}

func (d *dockerDeployment) validateCompanionRecovery() error {
	if err := d.validateCheckpointRecovery(); err != nil {
		return err
	}
	c := d.journal.Companion
	if c == nil {
		return nil
	}
	if c.Name != d.options.Companion || !containerNamePattern.MatchString(c.Name) || c.Name == d.name || !containerIDPattern.MatchString(c.Old) || c.Old == d.journal.Old || !strings.HasPrefix(c.OldImage, "sha256:") || !containerIDPattern.MatchString(strings.TrimPrefix(c.OldImage, "sha256:")) {
		return errors.New("invalid companion recovery identity")
	}
	for _, version := range []string{c.Version, c.OldVersion, c.CurrentVersion} {
		if _, err := parseVersion(version); err != nil {
			return err
		}
	}
	for _, id := range []string{c.Worker, c.Replacement} {
		if id != "" && !containerIDPattern.MatchString(id) {
			return errors.New("invalid companion recovery container")
		}
	}
	if c.Image != "" && (!strings.HasPrefix(c.Image, "sha256:") || !containerIDPattern.MatchString(strings.TrimPrefix(c.Image, "sha256:"))) {
		return errors.New("invalid companion replacement image")
	}
	if c.Worker != "" && (c.Worker == c.Old || c.Worker == d.journal.Old || c.Worker == c.Replacement) || c.Replacement != "" && (c.Replacement == c.Old || c.Replacement == d.journal.Old) {
		return errors.New("companion recovery identities overlap")
	}
	if c.Authorized && (c.Worker == "" || c.Image == "" || c.Phase == "prepared") || !c.Authorized && (c.Phase == "handoff" || c.Phase == "committed" || c.Replacement != "") || c.Phase == "committed" && c.Replacement == "" {
		return errors.New("invalid companion handoff ownership")
	}
	switch c.Phase {
	case "prepared", "handoff", "rolling_back", "committed":
		return nil
	default:
		return errors.New("invalid companion recovery phase")
	}
}

func (d *dockerDeployment) workerName() string { return "piped-update-handoff-" + d.journal.Nonce }

func (d *dockerDeployment) updaterArguments(worker bool) []string {
	o := d.options
	args := []string{"updater", "--container", d.name, "--directory", o.Directory, "--state-directory", filepath.Dir(d.pending), "--docker-socket", o.Socket, "--updater-container", o.Companion}
	if d.composeDirectory != "" {
		args = append(args, "--compose-directory", d.composeDirectory)
	}
	if worker {
		args = append(args, "--handoff", d.journal.Nonce)
	}
	return args
}

func companionConfig(info containerInfo, image string, args []string, nonce string, worker bool) (map[string]any, error) {
	config := map[string]any{}
	for key, value := range info.Config {
		config[key] = value
	}
	host, err := preservedHostConfig(info)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{}
	if err := json.Unmarshal(info.Config["Labels"], &labels); err != nil {
		return nil, err
	}
	if labels == nil {
		labels = map[string]string{}
	}
	if worker {
		labels = map[string]string{"io.piped.update.worker": nonce}
		host["NetworkMode"] = json.RawMessage(`"none"`)
		host["RestartPolicy"] = json.RawMessage(`{"Name":"unless-stopped"}`)
		host["PortBindings"] = json.RawMessage(`{}`)
		config["NetworkDisabled"] = true
	} else {
		labels["io.piped.update.companion"] = nonce
	}
	config["Image"], config["Cmd"], config["HostConfig"], config["Labels"] = image, args, host, labels
	config["Healthcheck"] = map[string]any{"Test": []string{"NONE"}}
	if !worker && len(networkEndpoints(info)) > 0 {
		config["NetworkingConfig"] = map[string]any{"EndpointsConfig": networkEndpoints(info)}
	}
	return config, nil
}

func (d *dockerDeployment) ownedContainer(ctx context.Context, name, label, image string) (containerInfo, error) {
	info, err := d.inspect(ctx, name)
	if err != nil {
		return info, err
	}
	var labels map[string]string
	if err := json.Unmarshal(info.Config["Labels"], &labels); err != nil {
		return info, err
	}
	if labels[label] != d.journal.Nonce || info.Image != image {
		return info, errors.New("refusing to alter an unrelated update container")
	}
	return info, nil
}

func (d *dockerDeployment) beginHandoff(ctx context.Context) error {
	c := d.journal.Companion
	c.Image = d.image
	if err := d.saveJournal(); err != nil {
		return err
	}
	old, err := d.inspect(ctx, c.Old)
	if err != nil {
		return err
	}
	config, err := companionConfig(old, c.OldImage, d.updaterArguments(true), d.journal.Nonce, true)
	if err != nil {
		return err
	}
	if _, err := d.request(ctx, http.MethodPost, "/containers/create?name="+d.workerName(), config); err != nil {
		return err
	}
	worker, err := d.ownedContainer(ctx, d.workerName(), "io.piped.update.worker", c.OldImage)
	if err != nil {
		return err
	}
	c.Worker = worker.ID
	if err := d.saveJournal(); err != nil {
		return err
	}
	if _, err := d.request(ctx, http.MethodPost, "/containers/"+worker.ID+"/start", nil); err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if err := waitReady(bounded, func() bool {
		var ready handoffReady
		return readUpdateState(filepath.Dir(d.pending), "worker-ready.json", &ready) == nil && ready.Nonce == d.journal.Nonce && ready.Container == c.Worker && ready.Version == c.OldVersion
	}); err != nil {
		return err
	}
	if err := writeUpdateState(d.options.Directory, progressName, Status{Current: c.Version, Managed: true, Phase: "checking", Message: "Updating the updater companion."}); err != nil {
		return err
	}
	c.Phase, c.Authorized = "handoff", true
	// Once publication is attempted, the worker may own recovery, even if the
	// directory sync reports an error. Never race it with an application rollback.
	if err := d.saveJournal(); err != nil {
		var actual dockerJournal
		if readUpdateState(filepath.Dir(d.pending), filepath.Base(d.pending), &actual) == nil && actual.Nonce == d.journal.Nonce && actual.Companion != nil && !actual.Companion.Authorized {
			c.Phase, c.Authorized = "prepared", false
			return err
		}
		return errors.Join(errHandoff, err)
	}
	return errHandoff
}

func (d *dockerDeployment) loadHandoff() error {
	if err := readUpdateState(filepath.Dir(d.pending), filepath.Base(d.pending), &d.journal); err != nil {
		return err
	}
	if !containerIDPattern.MatchString(d.journal.Old) || !nonceValid(d.journal.Nonce) {
		return errors.New("invalid update recovery journal")
	}
	if err := d.validateComposeRecovery(); err != nil {
		return err
	}
	if err := d.validateCompanionRecovery(); err != nil {
		return err
	}
	if d.journal.Companion == nil {
		return errors.New("missing companion handoff")
	}
	return nil
}

func (d *dockerDeployment) runHandoff(ctx context.Context) error {
	if err := d.negotiate(ctx); err != nil {
		return err
	}
	if err := d.loadHandoff(); errors.Is(err, os.ErrNotExist) {
		var result handoffResult
		if err := readUpdateState(filepath.Dir(d.pending), "result.json", &result); err != nil {
			return err
		}
		if result.Nonce != d.options.Handoff || !nonceValid(result.Nonce) || !containerIDPattern.MatchString(result.Worker) {
			return errors.New("completed worker does not match recovery")
		}
		d.journal.Nonce = result.Nonce
		worker, err := d.ownedContainer(ctx, result.Worker, "io.piped.update.worker", result.WorkerImage)
		if err != nil {
			return err
		}
		_, err = d.request(ctx, http.MethodDelete, "/containers/"+worker.ID+"?force=true&v=true", nil)
		return err
	} else if err != nil {
		return err
	}
	if d.journal.Nonce != d.options.Handoff {
		return errors.New("handoff operation does not match its journal")
	}
	c := d.journal.Companion
	worker, err := d.ownedContainer(ctx, d.workerName(), "io.piped.update.worker", c.OldImage)
	if err != nil {
		return err
	}
	if worker.ID != c.Worker || Version != c.OldVersion {
		return errors.New("handoff worker identity or version does not match")
	}
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(d.pending), "handoff.lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600) // #nosec G304 -- Fixed lock in the operator's verified private recovery directory, with symlinks rejected.
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	if c.Phase == "prepared" {
		// Keep the previous companion alive until Docker has monitored this worker
		// for ten seconds, so its restart policy protects the transfer of control.
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		if err := writeUpdateState(filepath.Dir(d.pending), "worker-ready.json", handoffReady{Nonce: d.journal.Nonce, Container: worker.ID, Version: Version}); err != nil {
			return err
		}
		prepared, stopPrepared := context.WithTimeout(ctx, 2*time.Minute)
		defer stopPrepared()
		if err := waitReady(prepared, func() bool { return d.loadHandoff() == nil && d.journal.Companion.Phase != "prepared" }); err != nil {
			return err
		}
	}
	bounded, cancel := context.WithTimeout(ctx, updateMaintenanceTimeout)
	defer cancel()
	if err := d.completeHandoff(bounded); err != nil {
		return err
	}
	// Docker finishes this request after terminating the disposable worker.
	_, err = d.request(ctx, http.MethodDelete, "/containers/"+worker.ID+"?force=true&v=true", nil)
	return err
}

func (d *dockerDeployment) completeHandoff(ctx context.Context) error {
	c := d.journal.Companion
	committed, err := d.checkpointCommitted(ctx)
	if err != nil {
		return err
	}
	if committed && c.Phase != "committed" {
		c.Phase = "committed"
		if err := d.saveJournal(); err != nil {
			return err
		}
	}
	if c.Phase == "committed" {
		return d.commitHandoff(ctx)
	}
	if c.Phase != "rolling_back" {
		err := d.replaceCompanion(ctx)
		if err == nil {
			err = d.commitHandoff(ctx)
		}
		if err == nil {
			return nil
		}
		if c.Phase == "committed" {
			return err
		}
		committed, statusErr := d.checkpointCommitted(ctx)
		if statusErr != nil {
			return errors.Join(err, statusErr)
		}
		if committed {
			c.Phase = "committed"
			return errors.Join(err, d.saveJournal())
		}
		c.Phase = "rolling_back"
		if saveErr := d.saveJournal(); saveErr != nil {
			return errors.Join(err, saveErr)
		}
	}
	recovery, cancel := context.WithTimeout(context.Background(), updateMaintenanceTimeout)
	defer cancel()
	return d.rollbackHandoff(recovery, true)
}

func (d *dockerDeployment) disconnectCompanion(ctx context.Context, info containerInfo) error {
	for name := range info.NetworkSettings.Networks {
		if name == "host" || name == "none" {
			continue
		}
		if _, err := d.request(ctx, http.MethodPost, "/networks/"+url.PathEscape(name)+"/disconnect", map[string]any{"Container": info.ID}); err != nil {
			return err
		}
	}
	return nil
}

func (d *dockerDeployment) replaceCompanion(ctx context.Context) error {
	c := d.journal.Companion
	old, err := d.inspect(ctx, c.Old)
	if err != nil {
		return err
	}
	oldName := strings.TrimPrefix(old.Name, "/")
	backup := c.Name + "-previous-" + old.ID[:12]
	if oldName != c.Name && oldName != backup {
		return errors.New("retained companion name does not match the update")
	}
	if oldName == c.Name {
		if _, err := d.request(ctx, http.MethodPost, "/containers/"+old.ID+"/stop?t=120", nil); err != nil {
			return err
		}
		if err := d.disconnectCompanion(ctx, old); err != nil {
			return err
		}
		if _, err := d.request(ctx, http.MethodPost, "/containers/"+old.ID+"/rename?name="+url.QueryEscape(backup), nil); err != nil {
			return err
		}
	}
	current, err := d.inspect(ctx, c.Name)
	var status engineError
	if errors.As(err, &status) && status == http.StatusNotFound {
		old.NetworkSettings.Networks = c.Networks
		config, err := companionConfig(old, c.Image, d.updaterArguments(false), d.journal.Nonce, false)
		if err != nil {
			return err
		}
		if _, err := d.request(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(c.Name), config); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if c.Replacement != "" && current.ID != c.Replacement {
		return errors.New("companion replacement identity changed")
	}
	current, err = d.ownedContainer(ctx, c.Name, "io.piped.update.companion", c.Image)
	if err != nil {
		return err
	}
	c.Replacement = current.ID
	if err := d.saveJournal(); err != nil {
		return err
	}
	if !current.State.Running {
		if _, err := d.request(ctx, http.MethodPost, "/containers/"+current.ID+"/start", nil); err != nil {
			return err
		}
	}
	return d.waitCompanion(ctx, current.ID, c.Version)
}

func (d *dockerDeployment) waitCompanion(ctx context.Context, id, version string) error {
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socketPath(d.options.Directory))
	}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	bounded, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return waitReady(bounded, func() bool {
		info, err := d.inspect(bounded, id)
		started, startErr := time.Parse(time.RFC3339Nano, info.State.StartedAt)
		if err != nil || !info.State.Running || startErr != nil || time.Since(started) < 10*time.Second {
			return false
		}
		data, err := get(bounded, client, "http://updater/ready", 4096)
		if err != nil {
			return false
		}
		var actual map[string]string
		var ready handoffReady
		return json.Unmarshal(data, &actual) == nil && actual["version"] == version && readUpdateState(filepath.Dir(d.pending), "companion-ready.json", &ready) == nil && ready.Nonce == d.journal.Nonce && ready.Container == id && ready.Version == version
	})
}

func (d *dockerDeployment) followHandoff(ctx context.Context, agent *Agent) error {
	c := d.journal.Companion
	worker, err := d.ownedContainer(ctx, c.Worker, "io.piped.update.worker", c.OldImage)
	if err != nil {
		return err
	}
	if !worker.State.Running {
		return errors.New("companion recovery worker is not running")
	}
	self, err := d.inspect(ctx, c.Name)
	if err != nil {
		return err
	}
	expected := c.Version
	if self.ID == c.Old {
		expected = c.OldVersion
	} else if self.ID != c.Replacement {
		return errors.New("companion is not part of the pending handoff")
	}
	if Version != expected {
		return errors.New("companion executable version does not match the handoff")
	}
	metadata, err := d.Current(ctx)
	if err != nil {
		return err
	}
	agent.status.Current, agent.status.Phase, agent.status.Message = metadata.Version, "checking", "Completing the updater companion handoff."
	agent.busy, agent.waiting = true, true
	nonce := d.journal.Nonce
	agent.waitingNonce = nonce
	return nil
}

func (d *dockerDeployment) handoffNonce() string { return d.journal.Nonce }

func (d *dockerDeployment) configureCompanionAgent(ctx context.Context, agent *Agent) error {
	self, err := d.inspect(ctx, d.options.Companion)
	if err != nil {
		return err
	}
	app, err := d.inspect(ctx, d.name)
	if err != nil {
		return err
	}
	storage := *d
	storage.old = app
	if err := storage.companionStorage(self); err != nil {
		return err
	}
	agent.ready = func(context.Context) error {
		state := &dockerDeployment{name: d.name, options: d.options, pending: d.pending, composeDirectory: d.composeDirectory, client: d.client, apiVersion: d.apiVersion}
		if err := state.loadHandoff(); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		c := state.journal.Companion
		expected := c.Version
		if self.ID == c.Old {
			expected = c.OldVersion
		} else if self.ID != c.Replacement {
			return errors.New("companion readiness is unrelated to recovery")
		}
		if Version != expected {
			return errors.New("companion readiness version does not match")
		}
		return writeUpdateState(filepath.Dir(d.pending), "companion-ready.json", handoffReady{Nonce: state.journal.Nonce, Container: self.ID, Version: Version})
	}
	agent.synchronize = func(ctx context.Context) error {
		agent.mu.Lock()
		waiting := agent.waiting
		nonce := agent.waitingNonce
		agent.mu.Unlock()
		if !waiting {
			return nil
		}
		var result handoffResult
		if err := readUpdateState(filepath.Dir(d.pending), "result.json", &result); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		if result.Nonce != nonce {
			return nil
		}
		if !containerIDPattern.MatchString(result.Worker) {
			return errors.New("invalid completed handoff worker")
		}
		_, workerErr := d.inspect(ctx, result.Worker)
		var workerStatus engineError
		if workerErr == nil {
			return nil
		}
		if !errors.As(workerErr, &workerStatus) || workerStatus != http.StatusNotFound {
			return workerErr
		}
		if _, err := os.Lstat(d.pending); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !result.Status.Managed || result.Status.Phase != "complete" && result.Status.Phase != "rolled_back" {
			return errors.New("invalid completed handoff status")
		}
		if result.HelperVersion != Version {
			return errors.New("completed handoff has a different companion version")
		}
		current, err := d.Current(ctx)
		if err != nil {
			return err
		}
		if current.Version != result.Status.Current {
			return errors.New("completed handoff has a different application version")
		}
		agent.checker.mu.Lock()
		agent.checker.current, agent.checker.checked, agent.checker.release = current.Version, time.Now(), result.Status.Available
		agent.checker.mu.Unlock()
		agent.mu.Lock()
		if agent.waiting && agent.waitingNonce == nonce {
			agent.status = result.Status
			agent.busy, agent.waiting, agent.closing = false, false, false
		}
		agent.mu.Unlock()
		return nil
	}
	return nil
}

func (d *dockerDeployment) finishHandoff(ctx context.Context, phase, message, helperVersion string) error {
	current, err := d.Current(ctx)
	if err != nil {
		return err
	}
	status := Status{Current: current.Version, Managed: true, Phase: phase, Message: message}
	if phase == "rolled_back" {
		status.Available = Release{Version: d.journal.Companion.Version, URL: repository + "/releases/tag/" + d.journal.Companion.Version}
		cleanOfficialCandidate(d.options.Directory, current.Version, d.journal.Companion.Version)
	}
	if err := writeUpdateState(filepath.Dir(d.pending), "result.json", handoffResult{Worker: d.journal.Companion.Worker, WorkerImage: d.journal.Companion.OldImage, Nonce: d.journal.Nonce, HelperVersion: helperVersion, Status: status}); err != nil {
		return err
	}
	if err := writeUpdateState(d.options.Directory, progressName, status); err != nil {
		return err
	}
	if err := removeJournal(d.pending); err != nil {
		return err
	}
	d.collectImages(ctx)
	return nil
}

// The active journal can be gone while its completed worker is still alive.
// Rebuild admission state from the receipt before serving requests after restart.
func (d *dockerDeployment) resumeCompletedHandoff(ctx context.Context, agent *Agent) error {
	if _, err := os.Lstat(d.pending); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var result handoffResult
	if err := readUpdateState(filepath.Dir(d.pending), "result.json", &result); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if !nonceValid(result.Nonce) || !containerIDPattern.MatchString(result.Worker) || !validImageID(result.WorkerImage) || !result.Status.Managed || result.Status.Phase != "complete" && result.Status.Phase != "rolled_back" {
		return errors.New("invalid completed companion recovery receipt")
	}
	d.journal.Nonce = result.Nonce
	_, workerErr := d.ownedContainer(ctx, result.Worker, "io.piped.update.worker", result.WorkerImage)
	var status engineError
	removed := errors.As(workerErr, &status) && status == http.StatusNotFound
	if workerErr != nil && !removed {
		return workerErr
	}
	if result.HelperVersion != Version {
		if removed {
			return nil // A completed receipt must not prevent a manual upgrade.
		}
		return errors.New("completed companion recovery has a different helper version")
	}
	current, err := d.Current(ctx)
	if err != nil {
		return err
	}
	if current.Version != result.Status.Current {
		if removed {
			return nil
		}
		return errors.New("completed recovery receipt does not match the application")
	}
	agent.mu.Lock()
	agent.waiting, agent.busy, agent.closing = true, true, true
	agent.waitingNonce = result.Nonce
	agent.status = result.Status
	if !removed {
		agent.status.Phase, agent.status.Message = "checking", "Waiting for the completed updater worker to finish cleanup."
	}
	agent.mu.Unlock()
	return agent.synchronize(ctx)
}

func (d *dockerDeployment) commitHandoff(ctx context.Context) error {
	c := d.journal.Companion
	if _, err := d.ownedContainer(ctx, d.name, "io.piped.update", c.Image); err != nil {
		return err
	}
	helper, err := d.ownedContainer(ctx, c.Name, "io.piped.update.companion", c.Image)
	if err != nil {
		return err
	}
	if helper.ID != c.Replacement {
		return errors.New("companion changed before update commitment")
	}
	for id, name := range map[string]string{d.journal.Old: d.name, c.Old: c.Name} {
		retained, err := d.inspect(ctx, id)
		var status engineError
		if c.Phase == "committed" && errors.As(err, &status) && status == http.StatusNotFound {
			continue
		}
		if err != nil {
			return err
		}
		if strings.TrimPrefix(retained.Name, "/") != name+"-previous-"+id[:12] || retained.State.Running {
			return errors.New("retained update container changed before commitment")
		}
	}
	if err := d.waitHealthy(ctx, 60*time.Second); err != nil {
		return err
	}
	if err := d.waitCompanion(ctx, c.Replacement, c.Version); err != nil {
		return err
	}
	if d.journal.Compose != nil {
		if err := d.composeState(d.journal.Compose.After, false, false); err != nil {
			return err
		}
	}
	if err := d.commitContainerCheckpoint(ctx, c.Version); err != nil {
		return err
	}
	c.Phase = "committed"
	if err := d.saveJournal(); err != nil {
		return err
	}
	for _, id := range []string{d.journal.Old, c.Old} {
		if _, err := d.request(ctx, http.MethodDelete, "/containers/"+id, nil); err != nil {
			var status engineError
			if !errors.As(err, &status) || status != http.StatusNotFound {
				return err
			}
		}
	}
	if err := pruneOfficialPlugins(d.options.Directory, c.CurrentVersion, c.Version); err != nil {
		slog.Warn("could not remove older official plugin snapshots", "error", err)
	}
	return d.finishHandoff(ctx, "complete", "Piped, its updater and installed official plugins were updated successfully.", c.Version)
}

func (d *dockerDeployment) restoreCompanion(ctx context.Context) error {
	c := d.journal.Companion
	old, err := d.inspect(ctx, c.Old)
	if err != nil {
		return err
	}
	name := strings.TrimPrefix(old.Name, "/")
	if name != c.Name && name != c.Name+"-previous-"+c.Old[:12] {
		return errors.New("retained companion is unrelated to recovery")
	}
	if name != c.Name {
		replacement, err := d.ownedContainer(ctx, c.Name, "io.piped.update.companion", c.Image)
		var status engineError
		if err == nil {
			if _, err := d.request(ctx, http.MethodDelete, "/containers/"+replacement.ID+"?force=true", nil); err != nil {
				return err
			}
		} else if !errors.As(err, &status) || status != http.StatusNotFound {
			return err
		}
		if _, err := d.request(ctx, http.MethodPost, "/containers/"+old.ID+"/rename?name="+url.QueryEscape(c.Name), nil); err != nil {
			return err
		}
	}
	if !old.State.Running {
		for network, endpoint := range c.Networks {
			if old.NetworkSettings.Networks[network] != nil {
				continue
			}
			if _, err := d.request(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", map[string]any{"Container": old.ID, "EndpointConfig": endpoint}); err != nil {
				return err
			}
		}
		if _, err := d.request(ctx, http.MethodPost, "/containers/"+old.ID+"/start", nil); err != nil {
			return err
		}
	}
	return nil
}

func (d *dockerDeployment) rollbackHandoff(ctx context.Context, worker bool) error {
	c := d.journal.Companion
	old, err := d.inspect(ctx, d.journal.Old)
	if err != nil {
		return err
	}
	if err := d.beginContainerRollback(ctx, old); err != nil {
		return err
	}
	if !worker {
		candidate, err := d.ownedContainer(ctx, d.workerName(), "io.piped.update.worker", c.OldImage)
		var status engineError
		if err == nil {
			if _, err := d.request(ctx, http.MethodDelete, "/containers/"+candidate.ID+"?force=true&v=true", nil); err != nil {
				return err
			}
		} else if !errors.As(err, &status) || status != http.StatusNotFound {
			return err
		}
	}
	c.Phase = "rolling_back"
	if err := d.saveJournal(); err != nil {
		return err
	}
	if err := d.restoreCompanion(ctx); err != nil {
		return err
	}
	if err := d.rollbackApplication(ctx); err != nil {
		return err
	}
	if worker {
		if err := d.waitCompanion(ctx, c.Old, c.OldVersion); err != nil {
			return err
		}
	}
	if d.journal.Checkpoint != nil {
		if err := d.commitContainerCheckpoint(ctx, d.journal.Checkpoint.Source.Version); err != nil {
			return err
		}
	}
	return d.finishHandoff(ctx, "rolled_back", "The update failed. The previous application and updater were restored.", c.OldVersion)
}
