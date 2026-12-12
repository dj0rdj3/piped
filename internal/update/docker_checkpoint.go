package update

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"piped/internal/recovery"
)

type containerCheckpoint struct {
	Source      Metadata        `json:"source"`
	Target      Metadata        `json:"target"`
	Image       string          `json:"image"`
	ID          string          `json:"id,omitempty"`
	BackingUp   bool            `json:"backing_up,omitempty"`
	Detached    bool            `json:"detached,omitempty"`
	Maintenance *maintenanceRun `json:"maintenance,omitempty"`
}

type maintenanceRun struct {
	Container string `json:"container,omitempty"`
	Image     string `json:"image"`
	Action    string `json:"action"`
}

func (d *dockerDeployment) validateCheckpointRecovery() error {
	checkpoint := d.journal.Checkpoint
	if checkpoint == nil {
		return nil // Retained journals from before coordinated SQL checkpoints.
	}
	if checkpoint.Source.validate() != nil || checkpoint.Target.validate() != nil {
		return errors.New("invalid checkpoint release identities")
	}
	source, _ := parseVersion(checkpoint.Source.Version)
	target, _ := parseVersion(checkpoint.Target.Version)
	if !newer(target, source) || checkpoint.Image != "" && !validImageID(checkpoint.Image) || checkpoint.BackingUp && !validImageID(checkpoint.Image) || checkpoint.Detached && !checkpoint.BackingUp {
		return errors.New("invalid checkpoint image or transition")
	}
	if checkpoint.ID != "" {
		decoded, err := hex.DecodeString(checkpoint.ID)
		if err != nil || len(decoded) != 32 || !checkpoint.BackingUp {
			return errors.New("invalid checkpoint operation identity")
		}
	}
	if run := checkpoint.Maintenance; run != nil {
		if !validImageID(run.Image) || run.Container != "" && !containerIDPattern.MatchString(run.Container) || run.Action != "prepare" && run.Action != "restore" && run.Action != "status" && run.Action != "rollback-intent" {
			return errors.New("invalid maintenance recovery intent")
		}
	}
	return nil
}

func (d *dockerDeployment) maintenanceName() string {
	return "piped-update-maintenance-" + d.journal.Nonce
}

func (d *dockerDeployment) maintenanceInfo(ctx context.Context, run *maintenanceRun) (containerInfo, error) {
	info, err := d.inspect(ctx, d.maintenanceName())
	if err != nil {
		return info, err
	}
	var labels map[string]string
	if err := json.Unmarshal(info.Config["Labels"], &labels); err != nil {
		return info, err
	}
	if info.Image != run.Image || run.Container != "" && run.Container != info.ID || labels["io.piped.update.maintenance"] != d.journal.Nonce || labels["io.piped.update.maintenance.action"] != run.Action {
		return info, errors.New("maintenance container does not match its private recovery journal")
	}
	return info, nil
}

// Maintenance uses the application's mounts, identity and isolation. It has no
// published ports, restart loop, application health probe or Docker access.
// Force a tiny local log solely for its bounded machine-readable reply, even
// when the application's operator-selected log driver cannot be read locally.
func (d *dockerDeployment) maintenanceConfiguration(old containerInfo, image, action string, arguments []string) (map[string]any, error) {
	configuration := map[string]any{}
	for key, value := range old.Config {
		configuration[key] = value
	}
	host, err := preservedHostConfig(old)
	if err != nil {
		return nil, err
	}
	host["RestartPolicy"] = json.RawMessage(`{"Name":"no"}`)
	host["AutoRemove"] = json.RawMessage(`false`)
	host["PortBindings"] = json.RawMessage(`{}`)
	host["PublishAllPorts"] = json.RawMessage(`false`)
	host["LogConfig"] = json.RawMessage(`{"Type":"local","Config":{"max-size":"1m","max-file":"1","compress":"false"}}`)
	configuration["HostConfig"] = host
	configuration["Image"] = image
	configuration["Entrypoint"] = []string{"/usr/local/bin/piped"}
	configuration["Cmd"] = append([]string{"update-checkpoint", "--action", action}, arguments...)
	configuration["Tty"], configuration["OpenStdin"] = false, false
	configuration["ExposedPorts"] = map[string]any{}
	configuration["Healthcheck"] = map[string]any{"Test": []string{"NONE"}}
	configuration["Labels"] = map[string]string{"io.piped.update.maintenance": d.journal.Nonce, "io.piped.update.maintenance.action": action}
	endpoints := map[string]map[string]json.RawMessage{}
	for name, endpoint := range d.journal.Networks {
		preserved := map[string]json.RawMessage{}
		for key, value := range endpoint {
			if key != "Aliases" && key != "Links" {
				preserved[key] = value
			}
		}
		endpoints[name] = preserved
	}
	if len(endpoints) > 0 {
		configuration["NetworkingConfig"] = map[string]any{"EndpointsConfig": endpoints}
	}
	if action == "status" || action == "rollback-intent" {
		configuration["NetworkDisabled"] = true
		host["NetworkMode"] = json.RawMessage(`"none"`)
		delete(configuration, "NetworkingConfig")
	}
	return configuration, nil
}

func (d *dockerDeployment) waitMaintenance(ctx context.Context, run *maintenanceRun) (containerInfo, error) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		info, err := d.maintenanceInfo(bounded, run)
		cancel()
		if err != nil {
			return info, err
		}
		if !info.State.Running {
			return info, nil
		}
		select {
		case <-ctx.Done():
			return info, ctx.Err()
		case <-ticker.C:
		}
	}
}

func maintenanceOutput(data []byte) ([]byte, error) {
	var output metadataOutput
	for len(data) > 0 {
		if len(data) < 8 || data[0] != 1 && data[0] != 2 || data[1] != 0 || data[2] != 0 || data[3] != 0 {
			return nil, errors.New("invalid Docker maintenance output frame")
		}
		length := int64(binary.BigEndian.Uint32(data[4:8]))
		if length > int64(len(data))-8 {
			return nil, io.ErrUnexpectedEOF
		}
		if data[0] == 1 {
			if _, err := output.Write(data[8 : 8+length]); err != nil {
				return nil, err
			}
		}
		data = data[8+length:]
	}
	return output.buffer.Bytes(), nil
}

func (d *dockerDeployment) removeMaintenance(ctx context.Context, run *maintenanceRun) error {
	info, err := d.maintenanceInfo(ctx, run)
	var status engineError
	if err != nil && !(errors.As(err, &status) && status == http.StatusNotFound) {
		return err
	}
	if err == nil {
		if info.State.Running {
			return errors.New("maintenance is still running; retain its recovery state")
		}
		// Never remove shared application volumes with a disposable container.
		if _, err := d.request(ctx, http.MethodDelete, "/containers/"+info.ID, nil); err != nil {
			return err
		}
	}
	d.journal.Checkpoint.Maintenance = nil
	return d.saveJournal()
}

func (d *dockerDeployment) runMaintenance(ctx context.Context, old containerInfo, image, action string, arguments ...string) ([]byte, error) {
	checkpoint := d.journal.Checkpoint
	if checkpoint == nil || !containerIDPattern.MatchString(strings.TrimPrefix(image, "sha256:")) || !strings.HasPrefix(image, "sha256:") {
		return nil, errors.New("maintenance requires a pinned checkpoint image")
	}
	if action != "prepare" && action != "restore" && action != "status" && action != "rollback-intent" {
		return nil, errors.New("unsupported container checkpoint operation")
	}
	if run := checkpoint.Maintenance; run != nil {
		info, err := d.maintenanceInfo(ctx, run)
		var status engineError
		if err != nil && !(errors.As(err, &status) && status == http.StatusNotFound) {
			return nil, err
		}
		if err == nil && info.State.Running {
			info, err = d.waitMaintenance(ctx, run)
			if err != nil {
				return nil, err
			}
		}
		if err == nil && run.Action == action && run.Image == image {
			return d.finishMaintenance(ctx, run, info)
		}
		if err := d.removeMaintenance(ctx, run); err != nil {
			return nil, err
		}
	}
	run := &maintenanceRun{Image: image, Action: action}
	checkpoint.Maintenance = run
	if err := d.saveJournal(); err != nil {
		return nil, err
	}
	configuration, err := d.maintenanceConfiguration(old, image, action, arguments)
	if err != nil {
		return nil, err
	}
	created, err := d.request(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(d.maintenanceName()), configuration)
	if err != nil {
		return nil, err // The named intent reconciles a lost create acknowledgement.
	}
	var result struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(created, &result); err != nil || !containerIDPattern.MatchString(result.ID) {
		return nil, errors.New("invalid maintenance container identity")
	}
	run.Container = result.ID
	if err := d.saveJournal(); err != nil {
		return nil, err
	}
	if _, err := d.request(ctx, http.MethodPost, "/containers/"+run.Container+"/start", nil); err != nil {
		return nil, err
	}
	info, err := d.waitMaintenance(ctx, run)
	if err != nil {
		return nil, err
	}
	return d.finishMaintenance(ctx, run, info)
}

func (d *dockerDeployment) finishMaintenance(ctx context.Context, run *maintenanceRun, info containerInfo) ([]byte, error) {
	if info.State.Status == "created" {
		if _, err := d.request(ctx, http.MethodPost, "/containers/"+info.ID+"/start", nil); err != nil {
			return nil, err
		}
		var err error
		info, err = d.waitMaintenance(ctx, run)
		if err != nil {
			return nil, err
		}
	}
	if info.State.Running || info.State.Status != "exited" {
		return nil, errors.New("maintenance has not reached a completed exit state")
	}
	var output []byte
	var operationErr error
	if info.State.ExitCode != 0 {
		operationErr = fmt.Errorf("checkpoint maintenance exited with status %d", info.State.ExitCode)
	} else {
		data, err := d.request(ctx, http.MethodGet, "/containers/"+info.ID+"/logs?stdout=true&stderr=false", nil)
		if err != nil {
			return nil, err
		}
		output, operationErr = maintenanceOutput(data)
	}
	return output, errors.Join(operationErr, d.removeMaintenance(ctx, run))
}

func (d *dockerDeployment) detachCheckpointNetworks(ctx context.Context, old containerInfo) error {
	checkpoint := d.journal.Checkpoint
	checkpoint.Detached = true
	if err := d.saveJournal(); err != nil {
		return err
	}
	current, err := d.inspect(ctx, old.ID)
	if err != nil {
		return err
	}
	if current.State.Running {
		return errors.New("application must stop before checkpoint networking is transferred")
	}
	for name := range d.journal.Networks {
		if name == "host" || name == "none" || current.NetworkSettings.Networks[name] == nil {
			continue
		}
		if _, err := d.request(ctx, http.MethodPost, "/networks/"+url.PathEscape(name)+"/disconnect", map[string]any{"Container": old.ID}); err != nil {
			return err
		}
	}
	return nil
}

func (d *dockerDeployment) containerCheckpointStatus(ctx context.Context, old containerInfo) (recovery.UpgradeStatus, error) {
	checkpoint := d.journal.Checkpoint
	if checkpoint == nil || !checkpoint.BackingUp && checkpoint.ID == "" {
		return recovery.UpgradeStatus{}, nil
	}
	data, err := d.runMaintenance(ctx, old, checkpoint.Image, "status")
	if err != nil {
		return recovery.UpgradeStatus{}, err
	}
	return decodeUpgradeStatus(data, checkpoint.Source, checkpoint.Target, checkpoint.ID)
}

func (d *dockerDeployment) Backup(ctx context.Context) error {
	checkpoint := d.journal.Checkpoint
	if checkpoint == nil {
		return errors.New("new container updates require a checkpoint-capable journal")
	}
	old, err := d.inspect(ctx, d.journal.Old)
	if err != nil {
		return err
	}
	if old.State.Running {
		return errors.New("the application must stop before its upgrade checkpoint")
	}
	checkpoint.BackingUp = true
	if err := d.saveJournal(); err != nil {
		return err
	}
	if err := d.detachCheckpointNetworks(ctx, old); err != nil {
		return err
	}
	if _, err := d.runMaintenance(ctx, old, old.Image, "prepare", "--target-version", checkpoint.Target.Version, "--target-schema", checkpoint.Target.Schema); err != nil {
		return err
	}
	status, err := d.containerCheckpointStatus(ctx, old)
	if err != nil {
		return err
	}
	if status.Phase != "ready" || status.ID == "" {
		return errors.New("container checkpoint was not verified before replacement")
	}
	checkpoint.ID = status.ID
	return d.saveJournal()
}

// Execute short readiness/commit commands in the ready application's existing
// network namespace. A database may authorize that fixed address, so a second
// container must not borrow it while the application is running.
func (d *dockerDeployment) execMaintenance(ctx context.Context, container string, arguments ...string) ([]byte, error) {
	if !containerIDPattern.MatchString(container) {
		return nil, errors.New("invalid maintenance execution container")
	}
	created, err := d.request(ctx, http.MethodPost, "/containers/"+container+"/exec", map[string]any{
		"Cmd":          append([]string{"/usr/local/bin/piped"}, arguments...),
		"AttachStdout": true,
		"AttachStderr": true,
		"AttachStdin":  false,
		"Tty":          false,
		"Privileged":   false,
	})
	if err != nil {
		return nil, err
	}
	var execution struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(created, &execution); err != nil || !containerIDPattern.MatchString(execution.ID) {
		return nil, errors.New("invalid Docker maintenance execution identity")
	}
	data, err := d.request(ctx, http.MethodPost, "/exec/"+execution.ID+"/start", map[string]any{"Detach": false, "Tty": false})
	if err != nil {
		return nil, err
	}
	inspected, err := d.request(ctx, http.MethodGet, "/exec/"+execution.ID+"/json", nil)
	if err != nil {
		return nil, err
	}
	var result struct {
		Container string `json:"ContainerID"`
		Running   bool   `json:"Running"`
		ExitCode  int    `json:"ExitCode"`
	}
	if err := json.Unmarshal(inspected, &result); err != nil {
		return nil, err
	}
	if result.Container != container || result.Running || result.ExitCode != 0 {
		return nil, errors.New("application maintenance command did not finish successfully")
	}
	return maintenanceOutput(data)
}

func (d *dockerDeployment) waitCheckpointReadiness(ctx context.Context, container string) error {
	bounded, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	return waitReady(bounded, func() bool {
		_, err := d.execMaintenance(bounded, container, "healthcheck")
		return err == nil
	})
}

func (d *dockerDeployment) commitContainerCheckpoint(ctx context.Context, version string) error {
	checkpoint := d.journal.Checkpoint
	if checkpoint == nil || checkpoint.ID == "" {
		return nil
	}
	application, err := d.inspect(ctx, d.name)
	if err != nil {
		return err
	}
	status, err := d.containerCheckpointStatus(ctx, application)
	if err != nil {
		return err
	}
	expected := checkpoint.Target
	if status.Phase == "restored" || status.Phase == "rolled_back" {
		expected = checkpoint.Source
	}
	metadata, err := d.metadataFor(ctx, application.ID)
	if err != nil {
		return err
	}
	if metadata != expected || version != expected.Version {
		return errors.New("checkpoint commit does not match the ready application image")
	}
	if err := d.waitCheckpointReadiness(ctx, application.ID); err != nil {
		return err
	}
	if _, err := d.execMaintenance(ctx, application.ID, "update-checkpoint", "--action", "commit"); err != nil {
		return err
	}
	// Once committed, healthcheck uses public readiness rather than its private
	// pre-commit challenge. Do not report completion while writes remain gated.
	return d.waitCheckpointReadiness(ctx, application.ID)
}

func (d *dockerDeployment) beginContainerRollback(ctx context.Context, old containerInfo) error {
	status, err := d.containerCheckpointStatus(ctx, old)
	if err != nil || status.ID == "" {
		return err
	}
	if status.Phase == "committed" {
		return recovery.ErrUpgradeCommitted
	}
	_, err = d.runMaintenance(ctx, old, d.journal.Checkpoint.Image, "rollback-intent")
	return err
}

func (d *dockerDeployment) restoreContainerCheckpoint(ctx context.Context, old containerInfo) error {
	status, err := d.containerCheckpointStatus(ctx, old)
	if err != nil || status.ID == "" {
		return err
	}
	if status.Phase == "committed" {
		return recovery.ErrUpgradeCommitted
	}
	if status.Phase == "restored" || status.Phase == "rolled_back" {
		return nil
	}
	checkpoint := d.journal.Checkpoint
	if checkpoint.ID == "" {
		checkpoint.ID = status.ID
		if err := d.saveJournal(); err != nil {
			return err
		}
	}
	if err := d.detachCheckpointNetworks(ctx, old); err != nil {
		return err
	}
	_, err = d.runMaintenance(ctx, old, checkpoint.Image, "restore")
	return err
}

func (d *dockerDeployment) checkpointCommitted(ctx context.Context) (bool, error) {
	if d.journal.Checkpoint == nil || d.journal.Checkpoint.ID == "" {
		return false, nil
	}
	application, err := d.inspect(ctx, d.name)
	if err != nil {
		var status engineError
		if !errors.As(err, &status) || status != http.StatusNotFound {
			return false, err
		}
		application, err = d.inspect(ctx, d.journal.Old)
		if err != nil {
			return false, err
		}
	}
	status, err := d.containerCheckpointStatus(ctx, application)
	return status.Phase == "committed", err
}

// A commit can succeed before its Docker reply or journal cleanup reaches the
// companion. Keep that database and finish the update instead of rolling back.
func (d *dockerDeployment) resumeCheckpointCommit(ctx context.Context) (bool, error) {
	committed, err := d.checkpointCommitted(ctx)
	if err != nil || !committed {
		return committed, err
	}
	checkpoint := d.journal.Checkpoint
	application, err := d.ownedContainer(ctx, d.name, "io.piped.update", checkpoint.Image)
	if err != nil {
		return true, err
	}
	if !application.State.Running {
		if err := d.Start(ctx); err != nil {
			return true, err
		}
	}
	return true, d.Healthy(ctx, checkpoint.Target.Version)
}
