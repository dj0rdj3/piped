package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func authorizedHandoffFixture(t *testing.T) (*dockerDeployment, *companionEngine) {
	t.Helper()
	d, e := companionFixture(t)
	preparePair(t, d)
	c := d.journal.Companion
	c.Image, c.Worker, c.Phase, c.Authorized = imageID, helperWorkerID, "handoff", true
	worker := containerFixture(t, helperWorkerID, d.workerName(), "", true)
	worker.Image = composeOldImage
	worker.Config["Labels"] = json.RawMessage(`{"io.piped.update.worker":"` + d.journal.Nonce + `"}`)
	e.containers[helperWorkerID] = worker
	if err := d.saveJournal(); err != nil {
		t.Fatal(err)
	}
	d.options.Handoff = d.journal.Nonce
	return d, e
}

func TestCompanionRecoveryResumesEveryReplacementBoundary(t *testing.T) {
	before := Version
	Version = "v1.0.0"
	t.Cleanup(func() { Version = before })
	for _, stage := range []string{"authorized", "stopped", "renamed", "created", "started", "committed", "journal-removed"} {
		t.Run(stage, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			helperProbeFixture(t, d, e)
			ctx := context.Background()
			if stage != "authorized" {
				if _, err := d.request(ctx, "POST", "/containers/"+helperOldID+"/stop", nil); err != nil {
					t.Fatal(err)
				}
			}
			if stage != "authorized" && stage != "stopped" {
				if _, err := d.request(ctx, "POST", "/containers/"+helperOldID+"/rename?name=piped-updater-previous-dddddddddddd", nil); err != nil {
					t.Fatal(err)
				}
			}
			if stage == "created" || stage == "started" || stage == "committed" || stage == "journal-removed" {
				old, _ := e.current(helperOldID)
				config, err := companionConfig(old, imageID, d.updaterArguments(false), d.journal.Nonce, false)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := d.request(ctx, "POST", "/containers/create?name=piped-updater", config); err != nil {
					t.Fatal(err)
				}
				d.journal.Companion.Replacement = helperNewID
				if stage != "created" {
					if _, err := d.request(ctx, "POST", "/containers/"+helperNewID+"/start", nil); err != nil {
						t.Fatal(err)
					}
				}
				if stage == "committed" || stage == "journal-removed" {
					d.journal.Companion.Phase = "committed"
					if _, err := d.request(ctx, "DELETE", "/containers/"+oldContainerID, nil); err != nil {
						t.Fatal(err)
					}
				}
				if err := d.saveJournal(); err != nil {
					t.Fatal(err)
				}
			}
			if stage == "journal-removed" {
				if err := d.finishHandoff(ctx, "complete", "Completed.", "v1.0.1"); err != nil {
					t.Fatal(err)
				}
			}
			worker := &dockerDeployment{name: d.name, options: d.options, pending: d.pending, client: d.client}
			if err := worker.runHandoff(ctx); err != nil {
				t.Fatal("interrupted handoff failed recovery", err)
			}
			helper, _ := e.current("piped-updater")
			app, _ := e.current("piped")
			if helper.ID != helperNewID || app.ID != newContainerID || !helper.State.Running || !app.State.Running {
				t.Fatal("recovery lost the updated pair", helper, app)
			}
			if _, ok := e.current(helperWorkerID); ok {
				t.Fatal("recovered worker was not cleaned up")
			}
		})
	}
}

func TestCompanionStartupReadinessAndCompletionKeepAdmissionClosed(t *testing.T) {
	before := Version
	Version = "v1.0.1"
	t.Cleanup(func() { Version = before })
	d, e := authorizedHandoffFixture(t)
	old := e.containers[helperOldID]
	old.Name = "/piped-updater-previous-dddddddddddd"
	old.State.Running = false
	e.containers[helperOldID] = old
	helper := containerFixture(t, helperNewID, "piped-updater", "", true)
	helper.Image = imageID
	helper.Mounts = e.containers[helperOldID].Mounts
	e.containers[helperNewID] = helper
	d.journal.Companion.Replacement = helperNewID
	if err := d.saveJournal(); err != nil {
		t.Fatal(err)
	}
	agent := newAgent(d, d.options.Directory)
	if err := d.configureCompanionAgent(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	if err := d.followHandoff(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	if err := agent.synchronize(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !agent.waiting || agent.start(context.Background(), "v1.0.2") {
		t.Fatal("pending handoff admitted an update")
	}
	response := httptest.NewRecorder()
	agent.handler(context.Background()).ServeHTTP(response, httptest.NewRequest("GET", "/ready", nil))
	if response.Code != 200 {
		t.Fatal(response.Code)
	}
	var ready handoffReady
	if err := readUpdateState(filepath.Dir(d.pending), "companion-ready.json", &ready); err != nil || ready.Container != helperNewID || ready.Version != "v1.0.1" {
		t.Fatal("companion did not prove private readiness", ready, err)
	}
	if err := d.finishHandoff(context.Background(), "complete", "Complete.", "v1.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := agent.synchronize(context.Background()); err != nil || !agent.waiting {
		t.Fatal("new update admitted before worker cleanup", err)
	}
	e.mu.Lock()
	delete(e.containers, helperWorkerID)
	e.mu.Unlock()
	if err := agent.synchronize(context.Background()); err != nil {
		t.Fatal(err)
	}
	if agent.waiting || agent.busy || agent.closing || agent.snapshot().Phase != "complete" {
		t.Fatal("completed handoff did not restore normal admission", agent.snapshot())
	}
	if err := agent.synchronize(context.Background()); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	agent.handler(context.Background()).ServeHTTP(response, httptest.NewRequest("GET", "/status", nil))
	if response.Code != http.StatusOK {
		t.Fatal("completion depended on an external release check", response.Code)
	}
}

func TestCompanionOwnershipFailuresRetainRecoveryAndUnrelatedContainers(t *testing.T) {
	for _, scenario := range []string{"missing-old", "old-name", "current-unrelated", "current-image", "current-labels", "inspect-error", "stop-error", "disconnect-error", "rename-error", "create-error", "save-error", "start-error"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			c := d.journal.Companion
			switch scenario {
			case "missing-old":
				delete(e.containers, helperOldID)
			case "old-name":
				old := e.containers[helperOldID]
				old.Name = "/unrelated"
				e.containers[helperOldID] = old
			case "inspect-error":
				e.failure = "GET /containers/" + helperOldID + "/json"
			case "stop-error":
				e.failure = "POST /containers/" + helperOldID + "/stop"
			case "disconnect-error":
				old := e.containers[helperOldID]
				old.NetworkSettings.Networks = map[string]map[string]json.RawMessage{"private": {}}
				e.containers[helperOldID] = old
				e.failure = "POST /networks/private/disconnect"
			case "rename-error":
				e.failure = "POST /containers/" + helperOldID + "/rename"
			case "create-error":
				e.failure = "POST /containers/create"
			default:
				old := e.containers[helperOldID]
				old.Name = "/piped-updater-previous-dddddddddddd"
				old.State.Running = false
				e.containers[helperOldID] = old
				helper := containerFixture(t, helperNewID, "piped-updater", "", true)
				helper.Image = imageID
				helper.Config["Labels"] = json.RawMessage(`{"io.piped.update.companion":"` + d.journal.Nonce + `"}`)
				switch scenario {
				case "current-unrelated":
					helper.Config["Labels"] = json.RawMessage(`{}`)
				case "current-image":
					helper.Image = composeOldImage
				case "current-labels":
					helper.Config["Labels"] = json.RawMessage(`[]`)
				case "save-error":
					d.pending = filepath.Join(d.pending, "missing", "journal")
				case "start-error":
					helper.State.Running = false
					e.failure = "POST /containers/" + helperNewID + "/start"
				}
				e.containers[helperNewID] = helper
				c.Replacement = helperNewID
			}
			if strings.HasPrefix(scenario, "current-") {
				// Reject ownership itself: an absent readiness socket must not
				// conceal a skipped identity check later in replacement.
				if _, err := d.ownedContainer(context.Background(), c.Name, "io.piped.update.companion", c.Image); err == nil {
					t.Fatal("foreign companion identity was accepted", scenario)
				}
			}
			if err := d.replaceCompanion(context.Background()); err == nil {
				t.Fatal("unsafe companion operation succeeded", scenario)
			}
			for _, call := range e.calls {
				if strings.HasPrefix(call, "DELETE /containers/"+helperNewID) {
					t.Fatal("unrelated replacement was deleted")
				}
			}
		})
	}
	d, e := authorizedHandoffFixture(t)
	info := e.containers[helperOldID]
	info.NetworkSettings.Networks = map[string]map[string]json.RawMessage{"host": {}, "none": {}}
	if err := d.disconnectCompanion(context.Background(), info); err != nil {
		t.Fatal(err)
	}
	info.NetworkSettings.Networks["private"] = map[string]json.RawMessage{}
	e.failure = "POST /networks/private/disconnect"
	if err := d.disconnectCompanion(context.Background(), info); err == nil {
		t.Fatal("network disconnect failure was ignored")
	}
}

func TestCompanionWorkerRejectsInvalidBootstrapAndCannotStealOwnership(t *testing.T) {
	before := Version
	Version = "v1.0.0"
	t.Cleanup(func() { Version = before })
	for _, scenario := range []string{"negotiate", "missing", "journal", "wrong-operation", "missing-worker", "worker-identity", "version", "lock-path"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			switch scenario {
			case "negotiate":
				e.failure = "GET /version"
			case "missing":
				if err := os.Remove(d.pending); err != nil {
					t.Fatal(err)
				}
			case "journal":
				if err := os.WriteFile(d.pending, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "wrong-operation":
				d.options.Handoff = strings.Repeat("0", 32)
			case "missing-worker":
				delete(e.containers, helperWorkerID)
			case "worker-identity":
				d.journal.Companion.Worker = helperNewID
				if err := d.saveJournal(); err != nil {
					t.Fatal(err)
				}
			case "version":
				d.journal.Companion.OldVersion = "v0.9.0"
				if err := d.saveJournal(); err != nil {
					t.Fatal(err)
				}
			case "lock-path":
				if err := os.Mkdir(filepath.Join(filepath.Dir(d.pending), "handoff.lock"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := d.runHandoff(context.Background()); err == nil {
				t.Fatal("invalid handoff worker gained ownership", scenario)
			}
			app, _ := e.current("piped")
			if app.ID != newContainerID || !app.State.Running {
				t.Fatal("failed bootstrap changed the running app")
			}
		})
	}
	d, _ := authorizedHandoffFixture(t)
	d.journal.Companion.Phase = "prepared"
	d.journal.Companion.Authorized = false
	if err := d.saveJournal(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.runHandoff(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled bootstrap transferred ownership", err)
	}
}
