package update

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func completedWorkerFixture(t *testing.T) (*dockerDeployment, *companionEngine) {
	t.Helper()
	target, engine := authorizedHandoffFixture(t)
	old := engine.containers[helperOldID]
	old.Name, old.State.Running = "/piped-updater-previous-dddddddddddd", false
	engine.containers[helperOldID] = old
	helper := containerFixture(t, helperNewID, "piped-updater", "", true)
	helper.Image, helper.Mounts = imageID, old.Mounts
	helper.Config["Labels"] = json.RawMessage(`{"io.piped.update.companion":"` + target.journal.Nonce + `"}`)
	engine.containers[helperNewID] = helper
	target.journal.Companion.Replacement = helperNewID
	target.journal.Companion.Phase = "committed"
	if err := target.finishHandoff(context.Background(), "complete", "Complete.", "v1.0.1"); err != nil {
		t.Fatal(err)
	}
	return target, engine
}

func TestCompanionRestartRebuildsCleanupFenceFromTheDurableReceipt(t *testing.T) {
	before := Version
	Version = "v1.0.1"
	defer func() { Version = before }()
	for _, phase := range []string{"complete", "rolled_back"} {
		t.Run(phase, func(t *testing.T) {
			target, engine := completedWorkerFixture(t)
			if _, err := os.Lstat(target.pending); !os.IsNotExist(err) {
				t.Fatal("fixture did not retire the active journal", err)
			}
			var result handoffResult
			state := filepath.Dir(target.pending)
			if err := readUpdateState(state, "result.json", &result); err != nil {
				t.Fatal(err)
			}
			result.Status.Phase = phase
			if err := writeUpdateState(state, "result.json", result); err != nil {
				t.Fatal(err)
			}
			restarted := &dockerDeployment{name: target.name, options: target.options, pending: target.pending, client: target.client, apiVersion: target.apiVersion}
			agent := newAgent(restarted, target.options.Directory)
			if err := restarted.configureCompanionAgent(context.Background(), agent); err != nil {
				t.Fatal(err)
			}
			if err := restarted.resumeCompletedHandoff(context.Background(), agent); err != nil {
				t.Fatal(err)
			}
			agent.status.Available = Release{Version: "v1.0.2"}
			if !agent.waiting || !agent.busy || agent.waitingNonce != result.Nonce || agent.start(context.Background(), "v1.0.2") {
				t.Fatal("restart admitted an update before its previous worker disappeared", agent.snapshot())
			}
			if err := agent.synchronize(context.Background()); err != nil || !agent.waiting {
				t.Fatal("live worker lost its admission fence", err)
			}
			delete(engine.containers, helperWorkerID)
			if err := agent.synchronize(context.Background()); err != nil || agent.waiting || agent.busy || agent.closing || agent.snapshot().Phase != phase {
				t.Fatal("worker cleanup did not restore the durable outcome", agent.snapshot(), err)
			}
			// Another restart after confirmed cleanup must remain usable.
			another := newAgent(restarted, target.options.Directory)
			if err := restarted.configureCompanionAgent(context.Background(), another); err != nil {
				t.Fatal(err)
			}
			if err := restarted.resumeCompletedHandoff(context.Background(), another); err != nil || another.waiting || another.snapshot().Phase != phase {
				t.Fatal("completed cleanup could not survive another restart", err)
			}
		})
	}
}

func TestCompanionRestartRejectsUnrelatedOrUnavailableCompletionState(t *testing.T) {
	before := Version
	Version = "v1.0.1"
	defer func() { Version = before }()
	for _, scenario := range []string{"pending lookup", "malformed", "nonce", "worker", "image", "unmanaged", "phase", "helper version", "app version", "app unavailable", "worker unavailable", "worker labels", "worker image"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := completedWorkerFixture(t)
			state := filepath.Dir(d.pending)
			var result handoffResult
			if err := readUpdateState(state, "result.json", &result); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "pending lookup":
				blocker := filepath.Join(state, "file")
				if err := os.WriteFile(blocker, nil, 0600); err != nil {
					t.Fatal(err)
				}
				d.pending = filepath.Join(blocker, "update.json")
			case "nonce":
				result.Nonce = "bad"
			case "worker":
				result.Worker = "bad"
			case "image":
				result.WorkerImage = "latest"
			case "unmanaged":
				result.Status.Managed = false
			case "phase":
				result.Status.Phase = "checking"
			case "helper version":
				result.HelperVersion = "v0.9.0"
			case "app version":
				result.Status.Current = "v0.9.0"
			case "app unavailable":
				e.failure = "GET /containers/piped/archive"
			case "worker unavailable":
				e.failure = "GET /containers/" + helperWorkerID + "/json"
			case "worker labels", "worker image":
				worker := e.containers[helperWorkerID]
				if scenario == "worker labels" {
					worker.Config["Labels"] = json.RawMessage(`{"io.piped.update.worker":"` + strings.Repeat("f", 32) + `"}`)
				} else {
					worker.Image = imageID
				}
				e.containers[helperWorkerID] = worker
			}
			if err := writeUpdateState(state, "result.json", result); err != nil {
				t.Fatal(err)
			}
			if scenario == "malformed" {
				if err := os.WriteFile(filepath.Join(state, "result.json"), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			agent := newAgent(d, d.options.Directory)
			if err := d.configureCompanionAgent(context.Background(), agent); err != nil {
				t.Fatal(err)
			}
			if err := d.resumeCompletedHandoff(context.Background(), agent); err == nil {
				t.Fatal("unsafe completion state reopened the updater", scenario)
			}
			if _, ok := e.current(helperWorkerID); !ok {
				t.Fatal("startup removed a worker before validation")
			}
		})
	}
}

func TestCompletedReceiptCannotPreventManualUpgradeAfterWorkerRemoval(t *testing.T) {
	before := Version
	defer func() { Version = before }()
	for _, scenario := range []string{"helper", "application"} {
		t.Run(scenario, func(t *testing.T) {
			Version = "v1.0.1"
			d, e := completedWorkerFixture(t)
			delete(e.containers, helperWorkerID)
			if scenario == "helper" {
				Version = "v1.0.2"
			} else {
				var result handoffResult
				if err := readUpdateState(filepath.Dir(d.pending), "result.json", &result); err != nil {
					t.Fatal(err)
				}
				result.Status.Current = "v0.9.0"
				if err := writeUpdateState(filepath.Dir(d.pending), "result.json", result); err != nil {
					t.Fatal(err)
				}
			}
			agent := newAgent(d, d.options.Directory)
			if err := d.configureCompanionAgent(context.Background(), agent); err != nil {
				t.Fatal(err)
			}
			if err := d.resumeCompletedHandoff(context.Background(), agent); err != nil || agent.waiting || agent.closing {
				t.Fatal("a cleaned historical receipt blocked manual deployment", err)
			}
		})
	}
}

func TestActiveJournalTakesPrecedenceOverPreviousCompletionReceipt(t *testing.T) {
	d, _ := companionFixture(t)
	if err := os.WriteFile(d.pending, []byte("active recovery"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(d.pending), "result.json"), []byte("old receipt must not be read yet"), 0600); err != nil {
		t.Fatal(err)
	}
	agent := newAgent(d, d.options.Directory)
	if err := d.resumeCompletedHandoff(context.Background(), agent); err != nil || agent.waiting {
		t.Fatal("old completion interfered with active journal recovery", err)
	}
}
