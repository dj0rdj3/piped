package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/recovery"
)

func TestContainerCheckpointRollbackDirectionIsDurableAndRepeatable(t *testing.T) {
	for _, action := range []string{"intent", "restore"} {
		for _, scenario := range []string{"absent", "ready", "restored", "rolled_back", "committed", "status failure", "lost operation", "operation journal", "disconnect failure"} {
			t.Run(action+"/"+scenario, func(t *testing.T) {
				d, model := dockerMaintenanceFixture(t)
				checkpoint := d.journal.Checkpoint
				checkpoint.Source = Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
				checkpoint.Target = Metadata{Version: "v1.0.1", Schema: strings.Repeat("b", 64)}
				checkpoint.Image, checkpoint.ID, checkpoint.BackingUp = imageID, strings.Repeat("7", 64), true
				status := recovery.UpgradeStatus{ID: checkpoint.ID, Source: checkpoint.Source.Version, Target: checkpoint.Target.Version, SourceSchema: checkpoint.Source.Schema, TargetSchema: checkpoint.Target.Schema, Phase: "ready"}
				switch scenario {
				case "absent":
					checkpoint.ID, checkpoint.BackingUp = "", false
				case "lost operation", "operation journal":
					checkpoint.ID = ""
				case "restored", "rolled_back", "committed":
					status.Phase = scenario
				}
				var mutations []string
				model.onStart = func(arguments []string) {
					if arguments[2] == "status" {
						model.output = encodeFixture(t, status)
						if scenario == "status failure" {
							model.exit = 1
						}
						if scenario == "operation journal" {
							d.pending = filepath.Join(d.pending, "absent", "pending")
						}
						return
					}
					mutations = append(mutations, arguments[2])
					if checkpoint.ID != status.ID && arguments[2] == "restore" {
						t.Error("restore ran before retaining its recovered operation")
					}
				}
				model.handle = func(r *http.Request) (int, string) {
					if strings.HasSuffix(r.URL.Path, "/"+oldContainerID+"/json") {
						return 200, encodeFixture(t, d.old)
					}
					if strings.HasSuffix(r.URL.Path, "/disconnect") {
						if scenario == "disconnect failure" {
							return 500, "synthetic disconnect failure"
						}
						return 200, ""
					}
					t.Error("rollback made an unrelated engine request", r.Method, r.URL)
					return 500, "unexpected"
				}
				var err error
				if action == "intent" {
					err = d.beginContainerRollback(context.Background(), d.old)
				} else {
					err = d.restoreContainerCheckpoint(context.Background(), d.old)
				}
				failed := scenario == "committed" || scenario == "status failure" || scenario == "operation journal" || action == "restore" && scenario == "disconnect failure"
				if (err != nil) != failed {
					t.Fatal("unexpected recovery decision", err)
				}
				if scenario == "committed" && !errors.Is(err, recovery.ErrUpgradeCommitted) {
					t.Fatal("committed writes were eligible for rollback", err)
				}
				expected := 0
				if !failed && scenario != "absent" && (action == "intent" || scenario != "restored" && scenario != "rolled_back") {
					expected = 1
				}
				if len(mutations) != expected {
					t.Fatal("recovery replayed or skipped a required direction decision", mutations, expected)
				}
				if expected == 1 {
					wanted := "restore"
					if action == "intent" {
						wanted = "rollback-intent"
					}
					if mutations[0] != wanted {
						t.Fatal("recovery chose the wrong maintenance operation", mutations)
					}
				}
			})
		}
	}
}

func TestContainerCheckpointCommitRequiresImageIdentityAndBothReadinessChecks(t *testing.T) {
	for _, scenario := range []string{"success", "restored source", "application missing", "status failed", "metadata failed", "wrong image", "wrong version", "private readiness", "commit failed", "public readiness"} {
		t.Run(scenario, func(t *testing.T) {
			d, model := dockerMaintenanceFixture(t)
			checkpoint := d.journal.Checkpoint
			checkpoint.Source = Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
			checkpoint.Target = Metadata{Version: "v1.0.1", Schema: strings.Repeat("b", 64)}
			checkpoint.Image, checkpoint.ID, checkpoint.BackingUp = imageID, strings.Repeat("7", 64), true
			status := recovery.UpgradeStatus{ID: checkpoint.ID, Source: checkpoint.Source.Version, Target: checkpoint.Target.Version, SourceSchema: checkpoint.Source.Schema, TargetSchema: checkpoint.Target.Schema, Phase: "ready"}
			metadata := checkpoint.Target
			if scenario == "restored source" {
				status.Phase, metadata = "restored", checkpoint.Source
			}
			version := metadata.Version
			if scenario == "wrong image" {
				metadata = checkpoint.Source
			} else if scenario == "wrong version" {
				version = checkpoint.Source.Version
			}
			application := containerFixture(t, newContainerID, "piped", d.journal.Nonce, true)
			application.Image = imageID
			model.onStart = func(arguments []string) {
				if arguments[2] != "status" {
					t.Error("commit unexpectedly launched an offline mutation", arguments)
				}
				model.output = encodeFixture(t, status)
				if scenario == "status failed" {
					model.exit = 1
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			executing := ""
			probes, commits := 0, 0
			model.handle = func(r *http.Request) (int, string) {
				path := strings.TrimPrefix(r.URL.Path, "/v1.57")
				switch path {
				case "/containers/piped/json":
					if scenario == "application missing" {
						return 404, ""
					}
					return 200, encodeFixture(t, application)
				case "/containers/" + newContainerID + "/archive":
					if scenario == "metadata failed" {
						return 500, "synthetic metadata failure"
					}
					return 200, archiveMetadata(t, metadata)
				case "/containers/" + newContainerID + "/exec":
					var input struct{ Cmd []string }
					if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Cmd) < 2 {
						t.Fatal("invalid maintenance command", err)
					}
					executing = input.Cmd[1]
					return 201, `{"Id":"` + strings.Repeat("e", 64) + `"}`
				case "/exec/" + strings.Repeat("e", 64) + "/start":
					if executing == "healthcheck" {
						probes++
						if scenario == "private readiness" || scenario == "public readiness" && commits == 1 {
							cancel()
							return 500, "synthetic readiness failure"
						}
					} else if executing == "update-checkpoint" {
						commits++
						if scenario == "commit failed" {
							return 500, "synthetic commit failure"
						}
					} else {
						t.Error("unexpected maintenance executable", executing)
					}
					return 200, string(maintenanceFrame(1, nil))
				case "/exec/" + strings.Repeat("e", 64) + "/json":
					return 200, encodeFixture(t, map[string]any{"ContainerID": newContainerID, "ExitCode": 0, "Running": false})
				default:
					t.Error("commit made an unrelated engine request", r.Method, r.URL)
					return 500, "unexpected"
				}
			}
			err := d.commitContainerCheckpoint(ctx, version)
			success := scenario == "success" || scenario == "restored source"
			if (err == nil) != success {
				t.Fatal("commit acknowledged an unverified application or refused verified readiness", err)
			}
			wantCommits, wantProbes := 0, 0
			switch scenario {
			case "success", "restored source", "public readiness":
				wantCommits, wantProbes = 1, 2
			case "commit failed":
				wantCommits, wantProbes = 1, 1
			case "private readiness":
				wantProbes = 1
			}
			if commits != wantCommits || probes != wantProbes {
				t.Fatal("commit crossed a failed prerequisite or skipped post-commit readiness", commits, probes, wantCommits, wantProbes)
			}
		})
	}
}

func TestContainerCheckpointNetworkingNeverTransfersFromALiveOrUnconfirmedApp(t *testing.T) {
	for _, scenario := range []string{"journal", "inspection", "running", "already detached"} {
		t.Run(scenario, func(t *testing.T) {
			d, model := dockerMaintenanceFixture(t)
			if scenario == "journal" {
				d.pending = filepath.Join(d.pending, "absent", "pending")
			}
			application := d.old
			application.State.Running = scenario == "running"
			if scenario == "already detached" {
				application.NetworkSettings.Networks = nil
			}
			inspected := false
			model.handle = func(r *http.Request) (int, string) {
				if strings.HasSuffix(r.URL.Path, "/"+oldContainerID+"/json") {
					inspected = true
					if scenario == "inspection" {
						return 500, "synthetic inspection failure"
					}
					return 200, encodeFixture(t, application)
				}
				t.Error("networking transferred without a confirmed stopped endpoint", r.Method, r.URL)
				return 500, "unexpected"
			}
			err := d.detachCheckpointNetworks(context.Background(), d.old)
			if (err == nil) != (scenario == "already detached") || inspected != (scenario != "journal") {
				t.Fatal("network transfer crossed a failed prerequisite", inspected, err)
			}
		})
	}
}

func TestContainerMaintenanceReconcilesAnUnstartedChildWithoutDiscardingFailedIntent(t *testing.T) {
	for _, scenario := range []string{"start", "wait", "journal"} {
		t.Run(scenario, func(t *testing.T) {
			d, model := dockerMaintenanceFixture(t)
			model.failCreate = true
			if _, err := d.runMaintenance(context.Background(), d.old, imageID, "status"); err == nil {
				t.Fatal("lost-create control did not leave an unstarted child")
			}
			reached := false
			model.intercept = func(r *http.Request) (int, string, bool) {
				path := strings.TrimPrefix(r.URL.Path, "/v1.57")
				if scenario == "start" && strings.HasSuffix(path, "/start") || scenario == "wait" && model.started && strings.HasSuffix(path, "/json") {
					reached = true
					return 500, "synthetic resumed child failure", true
				}
				return 0, "", false
			}
			if scenario == "journal" {
				// Reconcile the old child first. The next distinct operation must
				// record a returned container ID before it can start that child.
				if _, err := d.runMaintenance(context.Background(), d.old, imageID, "status"); err != nil {
					t.Fatal(err)
				}
				model.intercept = func(r *http.Request) (int, string, bool) {
					if strings.HasSuffix(r.URL.Path, "/containers/create") {
						reached = true
						d.pending = filepath.Join(d.pending, "absent", "pending")
						return 201, `{"Id":"` + candidateContainerID + `"}`, true
					}
					return 0, "", false
				}
			}
			starts, deletes := model.starts, model.deletes
			if _, err := d.runMaintenance(context.Background(), d.old, imageID, "status"); err == nil || !reached || d.journal.Checkpoint.Maintenance == nil || model.deletes != deletes {
				t.Fatal("failed reconciliation discarded its recoverable intent", reached, err)
			}
			if scenario != "wait" && model.starts != starts {
				t.Fatal("failed prerequisite started the maintenance child")
			}
		})
	}
}

func TestContainerCommittedRecoveryNeverFallsBackToDatabaseRollback(t *testing.T) {
	for _, scenario := range []string{"no checkpoint", "no operation", "inspection failed", "fallback missing", "fallback retained", "unrelated candidate", "candidate stopped"} {
		t.Run(scenario, func(t *testing.T) {
			d, model := dockerMaintenanceFixture(t)
			checkpoint := d.journal.Checkpoint
			checkpoint.Source = Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
			checkpoint.Target = Metadata{Version: "v1.0.1", Schema: strings.Repeat("b", 64)}
			checkpoint.Image, checkpoint.ID, checkpoint.BackingUp = imageID, strings.Repeat("7", 64), true
			if scenario == "no checkpoint" {
				d.journal.Checkpoint = nil
			} else if scenario == "no operation" {
				checkpoint.ID = ""
			}
			status := recovery.UpgradeStatus{ID: strings.Repeat("7", 64), Source: checkpoint.Source.Version, Target: checkpoint.Target.Version, SourceSchema: checkpoint.Source.Schema, TargetSchema: checkpoint.Target.Schema, Phase: "committed"}
			model.onStart = func(arguments []string) {
				if arguments[2] != "status" {
					t.Error("commit recovery attempted an offline database mutation", arguments)
				}
				model.output = encodeFixture(t, status)
			}
			application := containerFixture(t, newContainerID, "piped", d.journal.Nonce, scenario != "candidate stopped")
			application.Image = imageID
			inspections, starts := 0, 0
			model.handle = func(r *http.Request) (int, string) {
				path := strings.TrimPrefix(r.URL.Path, "/v1.57")
				switch path {
				case "/containers/piped/json":
					inspections++
					if scenario == "inspection failed" {
						return 500, "synthetic inspection failure"
					}
					if strings.HasPrefix(scenario, "fallback ") {
						return 404, ""
					}
					if scenario == "unrelated candidate" && inspections > 1 {
						application.Image = d.old.Image
					}
					return 200, encodeFixture(t, application)
				case "/containers/" + oldContainerID + "/json":
					if scenario == "fallback missing" {
						return 404, ""
					}
					return 200, encodeFixture(t, d.old)
				case "/containers/piped/start":
					starts++
					return 500, "synthetic start failure"
				default:
					t.Error("commit recovery made an unrelated engine request", r.Method, r.URL)
					return 500, "unexpected"
				}
			}
			var committed bool
			var err error
			if strings.HasPrefix(scenario, "fallback ") {
				committed, err = d.checkpointCommitted(context.Background())
			} else {
				committed, err = d.resumeCheckpointCommit(context.Background())
			}
			wantCommitted := scenario == "fallback retained" || scenario == "unrelated candidate" || scenario == "candidate stopped"
			wantFailure := scenario == "inspection failed" || scenario == "fallback missing" || scenario == "unrelated candidate" || scenario == "candidate stopped"
			if committed != wantCommitted || (err != nil) != wantFailure {
				t.Fatal("lost commit recovery changed the irreversible SQL decision", committed, err)
			}
			wantStarts := 0
			if scenario == "candidate stopped" {
				wantStarts = 1
			}
			if starts != wantStarts {
				t.Fatal("commit recovery skipped or repeated application startup", starts, wantStarts)
			}
		})
	}
}
