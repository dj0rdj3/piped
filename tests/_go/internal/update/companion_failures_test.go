package update

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCompanionHandoffFailsBeforeOwnershipTransfer(t *testing.T) {
	for _, scenario := range []string{"save-image", "inspect-old", "labels", "create", "inspect-worker", "save-worker", "start-worker", "readiness", "progress"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := companionFixture(t)
			preparePair(t, d)
			switch scenario {
			case "save-image":
				d.pending = filepath.Join(d.pending, "absent", "journal")
			case "inspect-old":
				e.failure = "GET /containers/" + helperOldID + "/json"
			case "labels":
				old := e.containers[helperOldID]
				old.Config["Labels"] = json.RawMessage(`[]`)
				e.containers[helperOldID] = old
			case "create":
				e.failure = "POST /containers/create"
			case "inspect-worker":
				e.failure = "GET /containers/" + d.workerName() + "/json"
			case "start-worker":
				e.failure = "POST /containers/" + helperWorkerID + "/start"
			case "progress":
				d.options.Directory = filepath.Join(d.options.Directory, "absent")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			if scenario == "progress" {
				if err := writeUpdateState(filepath.Dir(d.pending), "worker-ready.json", handoffReady{Nonce: d.journal.Nonce, Container: helperWorkerID, Version: "v1.0.0"}); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "save-worker" {
				// A successful create response followed by a durable-state failure must
				// leave rollback ownership with the existing companion.
				base := d.client.Transport
				d.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
					result, err := base.RoundTrip(r)
					if strings.HasSuffix(r.URL.Path, "/containers/"+d.workerName()+"/json") {
						d.pending = filepath.Join(d.pending, "absent", "journal")
					}
					return result, err
				})
			}
			err := d.beginHandoff(ctx)
			if err == nil || errors.Is(err, errHandoff) || d.journal.Companion.Authorized {
				t.Fatal("failed bootstrap transferred ownership", scenario, err)
			}
			helper, _ := e.current(helperOldID)
			if !helper.State.Running {
				t.Fatal("bootstrap stopped the existing companion")
			}
		})
	}
}

func TestCompanionCompletionNeverDeletesChangedContainers(t *testing.T) {
	for _, scenario := range []string{"app-owner", "helper-owner", "helper-id", "retained-app", "retained-helper", "retained-running", "inspect-backup", "delete-backup", "state-save", "result", "progress", "current", "prune"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			probe := *d
			helperProbeFixture(t, &probe, e)
			if err := d.replaceCompanion(context.Background()); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "app-owner":
				app := e.containers[newContainerID]
				app.Config["Labels"] = json.RawMessage(`{}`)
				e.containers[newContainerID] = app
			case "helper-owner":
				helper := e.containers[helperNewID]
				helper.Config["Labels"] = json.RawMessage(`{}`)
				e.containers[helperNewID] = helper
			case "helper-id":
				d.journal.Companion.Replacement = candidateContainerID
			case "retained-app":
				old := e.containers[oldContainerID]
				old.Name = "/operator-renamed"
				e.containers[oldContainerID] = old
			case "retained-helper":
				old := e.containers[helperOldID]
				old.Name = "/operator-renamed"
				e.containers[helperOldID] = old
			case "retained-running":
				old := e.containers[helperOldID]
				old.State.Running = true
				e.containers[helperOldID] = old
			case "inspect-backup":
				e.failure = "GET /containers/" + oldContainerID + "/json"
			case "delete-backup":
				e.failure = "DELETE /containers/" + oldContainerID
			case "state-save":
				// Keep the probe on its original private journal while denying
				// only the worker's durable commitment destination.
				state := privateDirectory(t)
				if err := writeUpdateState(state, "companion-ready.json", handoffReady{Nonce: d.journal.Nonce, Container: helperNewID, Version: "v1.0.1"}); err != nil {
					t.Fatal(err)
				}
				d.pending = filepath.Join(state, "update.json")
				if err := os.Mkdir(d.pending, 0700); err != nil {
					t.Fatal(err)
				}
			case "result":
				if err := os.Mkdir(filepath.Join(filepath.Dir(d.pending), "result.json"), 0700); err != nil {
					t.Fatal(err)
				}
			case "progress":
				if err := os.Mkdir(filepath.Join(d.options.Directory, progressName), 0700); err != nil {
					t.Fatal(err)
				}
			case "current":
				e.failure = "GET /containers/piped/archive"
			case "prune":
				if err := os.MkdirAll(filepath.Join(d.options.Directory, "official-updates"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(d.options.Directory, "official-updates", "invalid"), []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := d.commitHandoff(context.Background())
			if scenario == "prune" {
				if err != nil {
					t.Fatal("optional pruning prevented a verified commit", err)
				}
				return
			}
			if err == nil {
				t.Fatal("unsafe or failed commitment reported success", scenario)
			}
			if scenario == "app-owner" || scenario == "helper-owner" || scenario == "helper-id" || strings.HasPrefix(scenario, "retained-") || scenario == "inspect-backup" {
				if _, ok := e.current(oldContainerID); !ok {
					t.Fatal("invalid commitment deleted app backup")
				}
				if _, ok := e.current(helperOldID); !ok {
					t.Fatal("invalid commitment deleted companion backup")
				}
			}
		})
	}
}

func TestCompanionRollbackRetainsIntentOnEveryRecoveryFailure(t *testing.T) {
	for _, scenario := range []string{"inspect", "name", "ownership", "delete", "rename", "network", "start", "save", "app", "worker-inspect", "worker-delete", "worker-unrelated", "absent-worker"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			if err := d.replaceCompanionWithFixture(t, e); err != nil {
				t.Fatal(err)
			}
			c := d.journal.Companion
			retained := d.pending
			base := d.client.Transport
			saveReached := false
			switch scenario {
			case "inspect":
				e.failure = "GET /containers/" + helperOldID + "/json"
			case "name":
				old := e.containers[helperOldID]
				old.Name = "/unrelated"
				e.containers[helperOldID] = old
			case "ownership":
				new := e.containers[helperNewID]
				new.Config["Labels"] = json.RawMessage(`{}`)
				e.containers[helperNewID] = new
			case "delete":
				e.failure = "DELETE /containers/" + helperNewID
			case "rename":
				e.failure = "POST /containers/" + helperOldID + "/rename"
			case "network":
				old := e.containers[helperOldID]
				old.NetworkSettings.Networks = nil
				e.containers[helperOldID] = old
				c.Networks = map[string]map[string]json.RawMessage{"private": {}}
				e.failure = "POST /networks/private/connect"
			case "start":
				e.failure = "POST /containers/" + helperOldID + "/start"
			case "save":
				d.client.Transport = transportFunc(func(request *http.Request) (*http.Response, error) {
					response, err := base.RoundTrip(request)
					if err == nil && request.Method == http.MethodDelete && strings.HasSuffix(request.URL.Path, "/containers/"+helperWorkerID) {
						saveReached = true
						d.pending = filepath.Join(retained, "absent", "journal")
					}
					return response, err
				})
			case "app":
				e.failure = "GET /containers/" + oldContainerID + "/json"
			case "worker-inspect":
				e.failure = "GET /containers/" + d.workerName() + "/json"
			case "worker-delete":
				e.failure = "DELETE /containers/" + helperWorkerID
			case "worker-unrelated":
				worker := e.containers[helperWorkerID]
				worker.Config["Labels"] = json.RawMessage(`{}`)
				e.containers[helperWorkerID] = worker
			case "absent-worker":
				delete(e.containers, helperWorkerID)
			}
			err := d.rollbackHandoff(context.Background(), false)
			if scenario == "absent-worker" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("incomplete recovery reported success", scenario)
			}
			if scenario != "save" {
				if _, err := os.Stat(d.pending); err != nil {
					t.Fatal("failure lost durable recovery intent", err)
				}
			} else {
				if !saveReached || c.Phase != "rolling_back" || e.checkpoint.Phase != "rollback_pending" {
					t.Fatal("save failure did not reach publication after the durable rollback decision", saveReached, c.Phase, e.checkpoint.Phase)
				}
				if _, err := os.Stat(retained); err != nil {
					t.Fatal("failed publication discarded the earlier journal", err)
				}
				d.pending, d.client.Transport = retained, base
				if err := d.rollbackHandoff(context.Background(), false); err != nil {
					t.Fatal("rollback publication could not be retried", err)
				}
			}
		})
	}
}

// Model an already-started new helper without invoking readiness. Used to
// inspect rollback outcomes independently of the forward replacement method.
func (d *dockerDeployment) replaceCompanionWithFixture(t *testing.T, e *companionEngine) error {
	t.Helper()
	old := e.containers[helperOldID]
	old.Name = "/piped-updater-previous-dddddddddddd"
	old.State.Running = false
	e.containers[helperOldID] = old
	replacement := containerFixture(t, helperNewID, "piped-updater", "", true)
	replacement.Image = imageID
	replacement.Config["Labels"] = json.RawMessage(`{"io.piped.update.companion":"` + d.journal.Nonce + `"}`)
	e.containers[helperNewID] = replacement
	d.journal.Companion.Replacement = helperNewID
	return d.saveJournal()
}

func TestCompanionReadinessRequiresPrivateProofAndStableStartup(t *testing.T) {
	for _, scenario := range []string{"inspect", "stopped", "time", "young", "socket", "redirect", "invalid", "version", "no-proof", "wrong-proof"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			info := e.containers[helperWorkerID]
			switch scenario {
			case "inspect":
				e.failure = "GET /containers/" + helperWorkerID + "/json"
			case "stopped":
				info.State.Running = false
			case "time":
				info.State.StartedAt = "bad"
			case "young":
				info.State.StartedAt = time.Now().Format(time.RFC3339Nano)
			}
			if info.State.StartedAt == "" {
				info.State.StartedAt = "2020-01-01T00:00:00Z"
			}
			e.containers[helperWorkerID] = info
			if scenario != "socket" {
				listener, err := net.Listen("unix", socketPath(d.options.Directory))
				if err != nil {
					t.Fatal(err)
				}
				server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch scenario {
					case "redirect":
						http.Redirect(w, r, "http://unexpected.invalid", 302)
					case "invalid":
						_, _ = w.Write([]byte("{"))
					case "version":
						_, _ = w.Write([]byte(`{"version":"v0.9.0"}`))
					default:
						_, _ = w.Write([]byte(`{"version":"v1.0.1"}`))
					}
				})}
				go func() { _ = server.Serve(listener) }()
				t.Cleanup(func() { _ = server.Close() })
			}
			if scenario == "wrong-proof" {
				if err := writeUpdateState(filepath.Dir(d.pending), "companion-ready.json", handoffReady{Nonce: "other", Container: helperWorkerID, Version: "v1.0.1"}); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if err := d.waitCompanion(ctx, helperWorkerID, "v1.0.1"); err == nil {
				t.Fatal("unproven companion readiness accepted", scenario)
			}
		})
	}
}
