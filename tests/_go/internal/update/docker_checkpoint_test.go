package update

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"piped/internal/recovery"
)

func maintenanceFrame(stream byte, data []byte) []byte {
	header := []byte{stream, 0, 0, 0}
	header = binary.BigEndian.AppendUint32(header, uint32(len(data)))
	return append(header, data...)
}

func TestContainerMaintenanceOutputSeparatesStreamsAndBoundsReplies(t *testing.T) {
	data := append(maintenanceFrame(2, []byte("synthetic private diagnostic")), maintenanceFrame(1, []byte(`{"phase":"ready"}`))...)
	output, err := maintenanceOutput(data)
	if err != nil || string(output) != `{"phase":"ready"}` {
		t.Fatal("maintenance diagnostics entered its machine-readable reply", string(output), err)
	}
	for _, invalid := range [][]byte{{1}, {3, 0, 0, 0, 0, 0, 0, 0}, {1, 1, 0, 0, 0, 0, 0, 0}, {1, 0, 0, 0, 0, 0, 0, 5, 'x'}, {1, 0, 0, 0, 255, 255, 255, 255}, maintenanceFrame(1, bytes.Repeat([]byte{'x'}, 4097))} {
		if _, err := maintenanceOutput(invalid); err == nil {
			t.Fatal("invalid or oversized maintenance output was accepted")
		}
	}
}

type maintenanceModel struct {
	configuration map[string]any
	creates       int
	starts        int
	deletes       int
	present       bool
	started       bool
	exit          int
	failCreate    bool
	failLogs      bool
	image         string
	output        string
	status        string
	onStart       func([]string)
	handle        func(*http.Request) (int, string)
	intercept     func(*http.Request) (int, string, bool)
}

func dockerMaintenanceFixture(t *testing.T) (*dockerDeployment, *maintenanceModel) {
	t.Helper()
	model := &maintenanceModel{output: `{"phase":"ready"}`}
	var target *dockerDeployment
	target = dockerFixture(t, func(request *http.Request) (int, string) {
		if model.intercept != nil {
			if status, body, intercepted := model.intercept(request); intercepted {
				return status, body
			}
		}
		path := strings.TrimPrefix(request.URL.Path, "/v1.57")
		switch {
		case path == "/containers/create" && request.Method == http.MethodPost:
			if err := json.NewDecoder(request.Body).Decode(&model.configuration); err != nil {
				t.Fatal(err)
			}
			model.creates++
			model.image = model.configuration["Image"].(string)
			model.present, model.started = true, false
			if model.failCreate {
				model.failCreate = false
				return 500, "lost create acknowledgement"
			}
			return 201, `{"Id":"` + candidateContainerID + `"}`
		case path == "/containers/"+target.maintenanceName()+"/json":
			if !model.present {
				return 404, ""
			}
			status := "created"
			if model.started {
				status = "exited"
			}
			if model.status != "" {
				status = model.status
			}
			return 200, encodeFixture(t, map[string]any{"Id": candidateContainerID, "Name": "/" + target.maintenanceName(), "Image": model.image, "Config": map[string]any{"Labels": model.configuration["Labels"]}, "State": map[string]any{"Running": false, "Status": status, "ExitCode": model.exit}})
		case path == "/containers/"+candidateContainerID+"/start":
			model.starts++
			model.started = true
			if model.onStart != nil {
				var arguments []string
				for _, argument := range model.configuration["Cmd"].([]any) {
					arguments = append(arguments, argument.(string))
				}
				model.onStart(arguments)
			}
			return 204, ""
		case path == "/containers/"+candidateContainerID+"/logs":
			if model.failLogs {
				model.failLogs = false
				return 500, "lost logs response"
			}
			return 200, string(maintenanceFrame(1, []byte(model.output)))
		case path == "/containers/"+candidateContainerID && request.Method == http.MethodDelete:
			if request.URL.RawQuery != "" {
				t.Error("maintenance cleanup requested deletion of shared volumes")
			}
			model.deletes++
			model.present = false
			return 204, ""
		default:
			if model.handle != nil {
				return model.handle(request)
			}
			t.Errorf("unexpected maintenance request: %s %s", request.Method, request.URL)
			return 500, "unexpected request"
		}
	})
	target.old = containerFixture(t, oldContainerID, "piped", "", false)
	target.journal = dockerJournal{Old: oldContainerID, Nonce: strings.Repeat("5", 32), Networks: networkEndpoints(target.old), Checkpoint: &containerCheckpoint{}}
	return target, model
}

func TestContainerMetadataMaintenanceDoesNotBorrowTheLiveApplicationAddress(t *testing.T) {
	for _, action := range []string{"status", "rollback-intent"} {
		t.Run(action, func(t *testing.T) {
			d, model := dockerMaintenanceFixture(t)
			if _, err := d.runMaintenance(context.Background(), d.old, imageID, action); err != nil {
				t.Fatal(err)
			}
			host := model.configuration["HostConfig"].(map[string]any)
			if model.configuration["NetworkDisabled"] != true || host["NetworkMode"] != "none" || model.configuration["NetworkingConfig"] != nil {
				t.Fatal("metadata operation borrowed the running application's network", model.configuration)
			}
		})
	}
}

func TestContainerMaintenanceRetainsUnfinishedIntent(t *testing.T) {
	d, model := dockerMaintenanceFixture(t)
	model.status = "dead"
	if _, err := d.runMaintenance(context.Background(), d.old, imageID, "restore"); err == nil || !model.present || model.deletes != 0 || d.journal.Checkpoint.Maintenance == nil {
		t.Fatal("an incomplete maintenance process was acknowledged or discarded", err, model)
	}
}

func TestContainerCheckpointBackupAndLostCommitReplyKeepTheCommittedDatabase(t *testing.T) {
	d, model := dockerMaintenanceFixture(t)
	d.options.Directory = privateDirectory(t)
	source := Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
	target := Metadata{Version: "v1.0.1", Schema: strings.Repeat("b", 64)}
	d.journal.Checkpoint.Source, d.journal.Checkpoint.Target, d.journal.Checkpoint.Image = source, target, imageID
	old := d.old
	application := containerFixture(t, newContainerID, "piped", d.journal.Nonce, true)
	application.Image = imageID
	status := recovery.UpgradeStatus{}
	var commands []string
	model.onStart = func(arguments []string) {
		if len(arguments) < 3 || arguments[0] != "update-checkpoint" || arguments[1] != "--action" {
			t.Fatal("arbitrary maintenance command", arguments)
		}
		switch arguments[2] {
		case "prepare":
			if old.State.Running || model.image != old.Image || !reflect.DeepEqual(arguments[3:], []string{"--target-version", "v1.0.1", "--target-schema", strings.Repeat("b", 64)}) {
				t.Fatal("checkpoint ran online or lost its verified release binding", arguments)
			}
			status = recovery.UpgradeStatus{ID: strings.Repeat("7", 64), Phase: "ready", Source: source.Version, Target: target.Version, SourceSchema: source.Schema, TargetSchema: target.Schema}
		case "status":
			if model.image != imageID {
				t.Fatal("status used an unverified candidate image")
			}
			model.output = encodeFixture(t, status)
		default:
			t.Fatal("unexpected database maintenance mutation", arguments)
		}
	}
	var executing []string
	lostCommit := false
	commits := 0
	model.handle = func(request *http.Request) (int, string) {
		path := strings.TrimPrefix(request.URL.Path, "/v1.57")
		switch request.Method + " " + path {
		case "GET /containers/" + oldContainerID + "/json":
			return 200, encodeFixture(t, old)
		case "POST /networks/private/disconnect":
			old.NetworkSettings.Networks = nil
			return 200, ""
		case "GET /containers/piped/json":
			return 200, encodeFixture(t, application)
		case "GET /containers/" + newContainerID + "/archive":
			return 200, archiveMetadata(t, target)
		case "POST /containers/" + newContainerID + "/exec":
			var input struct {
				Cmd                                                      []string
				Privileged, Tty, AttachStdin, AttachStdout, AttachStderr bool
			}
			if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
				t.Fatal(err)
			}
			if input.Privileged || input.Tty || input.AttachStdin || !input.AttachStdout || !input.AttachStderr || len(input.Cmd) < 2 || input.Cmd[0] != "/usr/local/bin/piped" {
				t.Fatal("maintenance exec expanded privilege or lost its fixed entrypoint", input)
			}
			executing = input.Cmd
			return 201, `{"Id":"` + strings.Repeat("e", 64) + `"}`
		case "POST /exec/" + strings.Repeat("e", 64) + "/start":
			commands = append(commands, strings.Join(executing, " "))
			if reflect.DeepEqual(executing, []string{"/usr/local/bin/piped", "update-checkpoint", "--action", "commit"}) {
				status.Phase = "committed"
				commits++
				if !lostCommit {
					lostCommit = true
					return 500, "lost commit reply"
				}
			} else if !reflect.DeepEqual(executing, []string{"/usr/local/bin/piped", "healthcheck"}) {
				t.Fatal("unexpected executable operation", executing)
			}
			return 200, string(maintenanceFrame(1, nil))
		case "GET /exec/" + strings.Repeat("e", 64) + "/json":
			return 200, encodeFixture(t, map[string]any{"ContainerID": newContainerID, "Running": false, "ExitCode": 0})
		case "DELETE /containers/" + oldContainerID:
			if status.Phase != "committed" || commits != 2 {
				t.Fatal("previous container retired before commit reconciliation")
			}
			return 204, ""
		default:
			t.Errorf("unexpected checkpoint engine operation: %s %s", request.Method, request.URL)
			return 500, "unexpected"
		}
	}
	ctx := context.Background()
	if err := d.Backup(ctx); err != nil {
		t.Fatal(err)
	}
	if d.journal.Checkpoint.ID != strings.Repeat("7", 64) || !d.journal.Checkpoint.Detached || status.Phase != "ready" {
		t.Fatal("replacement could begin without a verified offline checkpoint")
	}
	if err := d.commitContainerCheckpoint(ctx, target.Version); err == nil || status.Phase != "committed" {
		t.Fatal("commit reply fault was not reached", err)
	}
	if _, err := os.Stat(d.pending); err != nil {
		t.Fatal("lost commit reply removed its recovery journal", err)
	}
	if err := d.beginContainerRollback(ctx, old); !errors.Is(err, recovery.ErrUpgradeCommitted) {
		t.Fatal("lost commit reply permitted database rollback", err)
	}
	resumed, err := d.resumeCheckpointCommit(ctx)
	if err != nil || !resumed || commits != 2 {
		t.Fatal("committed update did not complete safely after restart", resumed, err, commits)
	}
	if _, err := os.Stat(d.pending); !os.IsNotExist(err) {
		t.Fatal("completed update retained its recovery journal", err)
	}
	if len(commands) < 4 || commands[len(commands)-1] != "/usr/local/bin/piped healthcheck" {
		t.Fatal("completion skipped fresh public readiness after idempotent commit", commands)
	}
}

func TestContainerMaintenancePreservesAppIsolationAndNeverPublishesPorts(t *testing.T) {
	d, model := dockerMaintenanceFixture(t)
	output, err := d.runMaintenance(context.Background(), d.old, imageID, "prepare")
	if err != nil || string(output) != `{"phase":"ready"}` || model.creates != 1 || model.starts != 1 || model.deletes != 1 || model.present || d.journal.Checkpoint.Maintenance != nil {
		t.Fatal("maintenance did not finish and retire its private intent", string(output), err, model)
	}
	configuration := model.configuration
	for _, key := range []string{"Env", "WorkingDir", "User"} {
		before := encodeFixture(t, d.old.Config[key])
		after := encodeFixture(t, configuration[key])
		if before != after {
			t.Fatal("maintenance changed application identity or configuration", key, before, after)
		}
	}
	host := configuration["HostConfig"].(map[string]any)
	for _, key := range []string{"Binds", "CapDrop", "SecurityOpt"} {
		if encodeFixture(t, host[key]) != encodeFixture(t, d.old.HostConfig[key]) {
			t.Fatal("maintenance changed application mounts or isolation", key)
		}
	}
	if len(host["PortBindings"].(map[string]any)) != 0 || host["PublishAllPorts"] != false || host["RestartPolicy"].(map[string]any)["Name"] != "no" || host["AutoRemove"] != false {
		t.Fatal("maintenance published ports or enabled an unsafe restart/removal policy", host)
	}
	log := host["LogConfig"].(map[string]any)
	if log["Type"] != "local" || !reflect.DeepEqual(log["Config"], map[string]any{"max-size": "1m", "max-file": "1", "compress": "false"}) {
		t.Fatal("maintenance logging is unbounded or incompatible with a single-file local log", log)
	}
	if !reflect.DeepEqual(configuration["Cmd"], []any{"update-checkpoint", "--action", "prepare"}) || configuration["Tty"] != false || configuration["OpenStdin"] != false {
		t.Fatal("maintenance did not use the fixed noninteractive CLI", configuration)
	}
	endpoints := configuration["NetworkingConfig"].(map[string]any)["EndpointsConfig"].(map[string]any)
	endpoint := endpoints["private"].(map[string]any)
	if endpoint["Aliases"] != nil || endpoint["Links"] != nil || endpoint["IPAMConfig"] == nil {
		t.Fatal("maintenance stole application aliases or lost the reserved database network address", endpoint)
	}
}

func TestContainerMaintenanceReconcilesLostCreateAndReplyAcknowledgements(t *testing.T) {
	for _, scenario := range []string{"create acknowledgement", "reply acknowledgement"} {
		t.Run(scenario, func(t *testing.T) {
			d, model := dockerMaintenanceFixture(t)
			model.failCreate, model.failLogs = scenario == "create acknowledgement", scenario == "reply acknowledgement"
			if _, err := d.runMaintenance(context.Background(), d.old, imageID, "status"); err == nil || d.journal.Checkpoint.Maintenance == nil || !model.present {
				t.Fatal("lost acknowledgement discarded its reconciliation intent", err)
			}
			output, err := d.runMaintenance(context.Background(), d.old, imageID, "status")
			if err != nil || string(output) != `{"phase":"ready"}` || model.creates != 1 || model.starts != 1 || model.deletes != 1 {
				t.Fatal("reconciliation repeated work or lost the completed reply", string(output), err, model)
			}
		})
	}
}

func TestContainerMaintenanceRefusesUnpinnedImagesAndReportsFailedChild(t *testing.T) {
	d, model := dockerMaintenanceFixture(t)
	for _, image := range []string{"ghcr.io/dj0rdj3/piped:beta", "sha256:invalid", strings.Repeat("d", 64)} {
		if _, err := d.runMaintenance(context.Background(), d.old, image, "status"); err == nil || model.creates != 0 {
			t.Fatal("maintenance could execute an unpinned image", err)
		}
	}
	if _, err := d.runMaintenance(context.Background(), d.old, imageID, "untrusted"); err == nil {
		t.Fatal("arbitrary maintenance operation was accepted")
	}
	model.exit = 1
	if _, err := d.runMaintenance(context.Background(), d.old, imageID, "restore"); err == nil || !strings.Contains(err.Error(), "exited with status 1") || model.present {
		t.Fatal("failed maintenance was acknowledged or left an unmanaged container", err)
	}
	if _, err := maintenanceOutput(nil); err != nil {
		t.Fatal("empty successful maintenance reply was rejected", err)
	}
}
