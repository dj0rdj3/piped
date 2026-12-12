package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckpointJournalRejectsInvalidRecoveryIdentities(t *testing.T) {
	for _, scenario := range []string{"valid", "legacy", "source", "target", "older target", "unpinned image", "missing backup image", "detached without backup", "invalid operation", "operation without backup", "maintenance image", "maintenance container", "maintenance action"} {
		t.Run(scenario, func(t *testing.T) {
			checkpoint := &containerCheckpoint{
				Source: Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)},
				Target: Metadata{Version: "v1.0.1", Schema: strings.Repeat("b", 64)},
				Image:  imageID, ID: strings.Repeat("7", 64), BackingUp: true, Detached: true,
				Maintenance: &maintenanceRun{Container: candidateContainerID, Image: imageID, Action: "status"},
			}
			switch scenario {
			case "legacy":
				checkpoint = nil
			case "source":
				checkpoint.Source.Version = "development"
			case "target":
				checkpoint.Target.Schema = "invalid"
			case "older target":
				checkpoint.Target.Version = "v0.9.9"
			case "unpinned image":
				checkpoint.Image = "ghcr.io/dj0rdj3/piped:beta"
			case "missing backup image":
				checkpoint.Image = ""
			case "detached without backup":
				checkpoint.BackingUp, checkpoint.ID = false, ""
			case "invalid operation":
				checkpoint.ID = "not-an-operation"
			case "operation without backup":
				checkpoint.BackingUp, checkpoint.Detached = false, false
			case "maintenance image":
				checkpoint.Maintenance.Image = "unpinned"
			case "maintenance container":
				checkpoint.Maintenance.Container = "unrelated-container"
			case "maintenance action":
				checkpoint.Maintenance.Action = "shell"
			}
			d := &dockerDeployment{journal: dockerJournal{Checkpoint: checkpoint}}
			err := d.validateCheckpointRecovery()
			valid := scenario == "valid" || scenario == "legacy"
			if valid && err != nil || !valid && err == nil {
				t.Fatal("private recovery identity validation disagreed with the allowed transition", err)
			}
		})
	}
}

func TestMaintenanceInspectionRejectsUnrelatedContainers(t *testing.T) {
	for _, scenario := range []string{"engine failure", "invalid labels", "wrong image", "wrong container", "wrong operation", "wrong action"} {
		t.Run(scenario, func(t *testing.T) {
			var d *dockerDeployment
			calls := 0
			d = dockerFixture(t, func(r *http.Request) (int, string) {
				calls++
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/containers/"+d.maintenanceName()+"/json") {
					t.Error("inspection attempted a container mutation", r.Method, r.URL)
				}
				if scenario == "engine failure" {
					return 500, "synthetic engine error"
				}
				info := containerFixture(t, candidateContainerID, d.maintenanceName(), "", false)
				info.Image = imageID
				info.Config["Labels"] = json.RawMessage(encodeFixture(t, map[string]string{"io.piped.update.maintenance": d.journal.Nonce, "io.piped.update.maintenance.action": "status"}))
				switch scenario {
				case "invalid labels":
					info.Config["Labels"] = json.RawMessage(`[]`)
				case "wrong image":
					info.Image = "sha256:" + strings.Repeat("f", 64)
				case "wrong container":
					info.ID = oldContainerID
				case "wrong operation":
					info.Config["Labels"] = json.RawMessage(`{"io.piped.update.maintenance":"another operation","io.piped.update.maintenance.action":"status"}`)
				case "wrong action":
					info.Config["Labels"] = json.RawMessage(encodeFixture(t, map[string]string{"io.piped.update.maintenance": d.journal.Nonce, "io.piped.update.maintenance.action": "restore"}))
				}
				return 200, encodeFixture(t, info)
			})
			d.journal.Nonce = strings.Repeat("5", 32)
			if _, err := d.maintenanceInfo(context.Background(), &maintenanceRun{Container: candidateContainerID, Image: imageID, Action: "status"}); err == nil || calls != 1 {
				t.Fatal("unrelated maintenance container was accepted", calls, err)
			}
		})
	}
}

func TestMaintenanceExecutionRequiresSuccessfulBoundExit(t *testing.T) {
	for _, scenario := range []string{"success", "invalid container", "create failure", "create JSON", "create identity", "start failure", "inspect failure", "inspect JSON", "wrong container", "still running", "failed exit", "invalid output"} {
		t.Run(scenario, func(t *testing.T) {
			calls := 0
			execID := strings.Repeat("e", 64)
			d := dockerFixture(t, func(r *http.Request) (int, string) {
				calls++
				path := strings.TrimPrefix(r.URL.Path, "/v1.57")
				switch r.Method + " " + path {
				case "POST /containers/" + newContainerID + "/exec":
					var input struct {
						Cmd                          []string
						Privileged, Tty, AttachStdin bool
					}
					if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
						t.Fatal(err)
					}
					if strings.Join(input.Cmd, " ") != "/usr/local/bin/piped healthcheck" || input.Privileged || input.Tty || input.AttachStdin {
						t.Error("readiness execution changed its command or privileges", input)
					}
					if scenario == "create failure" {
						return 500, "synthetic create failure"
					}
					if scenario == "create JSON" {
						return 201, "{"
					}
					if scenario == "create identity" {
						return 201, `{"Id":"unrelated"}`
					}
					return 201, `{"Id":"` + execID + `"}`
				case "POST /exec/" + execID + "/start":
					if scenario == "start failure" {
						return 500, "synthetic start failure"
					}
					if scenario == "invalid output" {
						return 200, "unframed output"
					}
					return 200, string(maintenanceFrame(1, []byte("ready")))
				case "GET /exec/" + execID + "/json":
					if scenario == "inspect failure" {
						return 500, "synthetic inspection failure"
					}
					if scenario == "inspect JSON" {
						return 200, "{"
					}
					container, exit := newContainerID, 0
					if scenario == "wrong container" {
						container = oldContainerID
					}
					if scenario == "failed exit" {
						exit = 1
					}
					return 200, encodeFixture(t, map[string]any{"ContainerID": container, "Running": scenario == "still running", "ExitCode": exit})
				default:
					t.Error("unexpected maintenance operation", r.Method, path)
					return 500, "unexpected"
				}
			})
			container := newContainerID
			if scenario == "invalid container" {
				container = "unrelated"
			}
			output, err := d.execMaintenance(context.Background(), container, "healthcheck")
			if scenario == "success" {
				if err != nil || string(output) != "ready" || calls != 3 {
					t.Fatal("successful bound readiness was rejected", string(output), calls, err)
				}
			} else if err == nil || len(output) != 0 || scenario == "invalid container" && calls != 0 {
				t.Fatal("failed or unrelated execution was acknowledged", string(output), calls, err)
			}
		})
	}
}

func TestMaintenanceProtocolFailuresRetainOnlyRecoverableIntent(t *testing.T) {
	for _, scenario := range []string{"journal publication", "invalid mounts", "create identity", "start", "inspect", "logs", "output", "cleanup"} {
		t.Run(scenario, func(t *testing.T) {
			d, model := dockerMaintenanceFixture(t)
			reached := false
			switch scenario {
			case "journal publication":
				d.pending = filepath.Join(d.pending, "unavailable-parent", "pending")
				reached = true
			case "invalid mounts":
				d.old.Mounts = []containerMount{{Type: "volume", Destination: "/state", Name: "allocated-volume"}}
				d.old.HostConfig["Binds"] = json.RawMessage(`true`)
				reached = true
			}
			model.intercept = func(r *http.Request) (int, string, bool) {
				path := strings.TrimPrefix(r.URL.Path, "/v1.57")
				if scenario == "create identity" && path == "/containers/create" {
					reached = true
					return 201, `{"Id":"unrelated"}`, true
				}
				if scenario == "start" && strings.HasSuffix(path, "/start") || scenario == "inspect" && strings.HasSuffix(path, "/json") || scenario == "logs" && strings.HasSuffix(path, "/logs") || scenario == "cleanup" && r.Method == http.MethodDelete {
					reached = true
					return 500, "synthetic engine failure", true
				}
				if scenario == "output" && strings.HasSuffix(path, "/logs") {
					reached = true
					return 200, "incomplete frame", true
				}
				return 0, "", false
			}
			if _, err := d.runMaintenance(context.Background(), d.old, imageID, "status"); err == nil || !reached {
				t.Fatal("maintenance acknowledged a failed protocol or storage boundary", reached, err)
			}
			if scenario == "output" {
				if model.present || d.journal.Checkpoint.Maintenance != nil {
					t.Fatal("finished child with invalid output was not retired safely")
				}
			} else if d.journal.Checkpoint.Maintenance == nil {
				t.Fatal("failed maintenance discarded the intent required to reconcile its child")
			}
			if (scenario == "journal publication" || scenario == "invalid mounts") && model.creates != 0 {
				t.Fatal("maintenance started before private intent and mount validation")
			}
		})
	}
}

func TestMaintenanceCleanupAndWaitDoNotDiscardRunningChildren(t *testing.T) {
	for _, scenario := range []string{"running", "inspect failure", "already absent", "wait cancelled", "wait inspect failure"} {
		t.Run(scenario, func(t *testing.T) {
			d, model := dockerMaintenanceFixture(t)
			run := &maintenanceRun{Container: candidateContainerID, Image: imageID, Action: "status"}
			d.journal.Checkpoint.Maintenance = run
			model.intercept = func(r *http.Request) (int, string, bool) {
				if !strings.HasSuffix(r.URL.Path, "/json") {
					t.Error("running-child reconciliation attempted an unexpected mutation", r.Method, r.URL)
					return 500, "unexpected", true
				}
				if scenario == "inspect failure" || scenario == "wait inspect failure" {
					return 500, "synthetic inspection failure", true
				}
				if scenario == "already absent" {
					return 404, "absent", true
				}
				info := containerFixture(t, candidateContainerID, d.maintenanceName(), "", true)
				info.Image = imageID
				info.Config["Labels"] = json.RawMessage(encodeFixture(t, map[string]string{"io.piped.update.maintenance": d.journal.Nonce, "io.piped.update.maintenance.action": "status"}))
				return 200, encodeFixture(t, info), true
			}
			if strings.HasPrefix(scenario, "wait ") {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
				defer cancel()
				_, err := d.waitMaintenance(ctx, run)
				if err == nil || scenario == "wait cancelled" && !errors.Is(err, context.DeadlineExceeded) || d.journal.Checkpoint.Maintenance != run {
					t.Fatal("unfinished maintenance lost its bounded wait or recovery intent", err)
				}
				return
			}
			err := d.removeMaintenance(context.Background(), run)
			if scenario == "already absent" {
				if err != nil || d.journal.Checkpoint.Maintenance != nil {
					t.Fatal("confirmed absent child blocked journal cleanup", err)
				}
			} else if err == nil || d.journal.Checkpoint.Maintenance != run {
				t.Fatal("unconfirmed or running child was discarded", err)
			}
			if model.deletes != 0 {
				t.Fatal("cleanup removed a running or unconfirmed child")
			}
		})
	}
}

func TestContainerBackupRefusesEveryUnverifiedOfflineTransition(t *testing.T) {
	for _, scenario := range []string{"missing checkpoint", "inspection", "running application", "journal", "disconnect", "prepare", "status", "malformed status", "not ready", "missing operation"} {
		t.Run(scenario, func(t *testing.T) {
			d, model := dockerMaintenanceFixture(t)
			source := Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
			target := Metadata{Version: "v1.0.1", Schema: strings.Repeat("b", 64)}
			d.journal.Checkpoint.Source, d.journal.Checkpoint.Target, d.journal.Checkpoint.Image = source, target, imageID
			old := d.old
			if scenario == "missing checkpoint" {
				d.journal.Checkpoint = nil
			} else if scenario == "running application" {
				old.State.Running = true
			} else if scenario == "journal" {
				d.pending = filepath.Join(d.pending, "missing", "pending")
			}
			model.handle = func(r *http.Request) (int, string) {
				path := strings.TrimPrefix(r.URL.Path, "/v1.57")
				if path == "/containers/"+oldContainerID+"/json" {
					if scenario == "inspection" {
						return 500, "synthetic application inspection failure"
					}
					return 200, encodeFixture(t, old)
				}
				if path == "/networks/private/disconnect" {
					if scenario == "disconnect" {
						return 500, "synthetic disconnect failure"
					}
					old.NetworkSettings.Networks = nil
					return 200, ""
				}
				t.Error("offline backup attempted an unrelated engine operation", r.Method, r.URL)
				return 500, "unexpected"
			}
			model.onStart = func(arguments []string) {
				switch arguments[2] {
				case "prepare":
					if old.State.Running {
						t.Error("backup launched while application writes were active")
					}
					if scenario == "prepare" {
						model.exit = 1
					}
				case "status":
					status := map[string]any{"id": strings.Repeat("7", 64), "phase": "ready", "source": source.Version, "target": target.Version, "source_schema": source.Schema, "target_schema": target.Schema}
					if scenario == "status" {
						model.exit = 1
					}
					if scenario == "not ready" {
						status["phase"] = "creating"
					}
					model.output = encodeFixture(t, status)
					if scenario == "malformed status" {
						model.output = "{"
					}
					if scenario == "missing operation" {
						model.output = "{}"
					}
				default:
					t.Error("offline backup ran an unrelated maintenance action", arguments)
				}
			}
			if err := d.Backup(context.Background()); err == nil {
				t.Fatal("unverified offline transition was admitted")
			}
			if checkpoint := d.journal.Checkpoint; checkpoint != nil && checkpoint.ID != "" {
				t.Fatal("failed backup published an operation as verified")
			}
			if (scenario == "missing checkpoint" || scenario == "inspection" || scenario == "running application" || scenario == "journal" || scenario == "disconnect") && model.creates != 0 {
				t.Fatal("maintenance started before offline exclusion and durable intent")
			}
		})
	}
}

func TestMaintenanceReconciliationRetainsFailedOrRunningEarlierIntent(t *testing.T) {
	for _, scenario := range []string{"inspection", "running", "running inspection", "earlier cleanup"} {
		t.Run(scenario, func(t *testing.T) {
			d, model := dockerMaintenanceFixture(t)
			action := "status"
			if scenario == "earlier cleanup" {
				action = "prepare"
			}
			run := &maintenanceRun{Container: candidateContainerID, Image: imageID, Action: action}
			d.journal.Checkpoint.Maintenance = run
			model.image, model.present, model.started = imageID, true, true
			labels := map[string]string{"io.piped.update.maintenance": d.journal.Nonce, "io.piped.update.maintenance.action": action}
			model.configuration = map[string]any{"Labels": labels}
			inspections := 0
			reached := false
			model.intercept = func(r *http.Request) (int, string, bool) {
				if r.Method == http.MethodDelete && scenario == "earlier cleanup" {
					reached = true
					return 500, "synthetic cleanup failure", true
				}
				if strings.HasSuffix(r.URL.Path, "/json") {
					inspections++
					if scenario == "inspection" || scenario == "running inspection" && inspections > 1 {
						reached = true
						return 500, "synthetic inspection failure", true
					}
					if strings.HasPrefix(scenario, "running") {
						if inspections > 1 {
							reached = true
						}
						info := containerFixture(t, candidateContainerID, d.maintenanceName(), "", true)
						info.Image = imageID
						info.Config["Labels"] = json.RawMessage(encodeFixture(t, labels))
						return 200, encodeFixture(t, info), true
					}
				}
				return 0, "", false
			}
			budget := 3 * time.Second
			if scenario == "running" {
				budget = 50 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(context.Background(), budget)
			defer cancel()
			if _, err := d.runMaintenance(ctx, d.old, imageID, "status"); err == nil || !reached || d.journal.Checkpoint.Maintenance != run || model.creates != 0 || model.deletes != 0 {
				t.Fatal("unfinished earlier work was replayed or discarded", reached, err)
			}
			model.intercept = nil
			if _, err := d.runMaintenance(context.Background(), d.old, imageID, "status"); err != nil {
				t.Fatal("retained maintenance could not reconcile after recovery", err)
			}
			expectedCreates := 0
			if scenario == "earlier cleanup" {
				expectedCreates = 1
			}
			if model.creates != expectedCreates || model.starts != expectedCreates || model.present || d.journal.Checkpoint.Maintenance != nil {
				t.Fatal("reconciliation replayed an already completed operation", model.creates, model.starts)
			}
		})
	}
}
