package update

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompanionFollowingRejectsForeignOrUnavailableRecovery(t *testing.T) {
	before := Version
	Version = "v1.0.0"
	t.Cleanup(func() { Version = before })
	for _, scenario := range []string{"worker-inspect", "worker-stopped", "self-inspect", "self-unrelated", "version", "app-metadata", "old-companion"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			agent := newAgent(d, d.options.Directory)
			switch scenario {
			case "worker-inspect":
				e.failure = "GET /containers/" + helperWorkerID + "/json"
			case "worker-stopped":
				worker := e.containers[helperWorkerID]
				worker.State.Running = false
				e.containers[helperWorkerID] = worker
			case "self-inspect":
				e.failure = "GET /containers/piped-updater/json"
			case "self-unrelated":
				old := e.containers[helperOldID]
				old.ID = helperNewID
				e.containers[helperOldID] = old
			case "version":
				d.journal.Companion.OldVersion = "v0.9.0"
			case "app-metadata":
				e.failure = "GET /containers/piped/archive"
			}
			err := d.followHandoff(context.Background(), agent)
			if scenario == "old-companion" {
				if err != nil || !agent.waiting || agent.waitingNonce != d.journal.Nonce {
					t.Fatal("retained companion did not follow recovery", err)
				}
				return
			}
			if err == nil || agent.waiting {
				t.Fatal("unrelated handoff accepted", scenario, err)
			}
		})
	}
}

func TestCompanionPrivateReadinessBindsVersionAndContainerIdentity(t *testing.T) {
	before := Version
	Version = "v1.0.0"
	t.Cleanup(func() { Version = before })
	for _, scenario := range []string{"inspect", "app-inspect", "storage", "no-journal", "invalid-journal", "unrelated", "version", "old"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			agent := newAgent(d, d.options.Directory)
			if scenario == "inspect" {
				e.failure = "GET /containers/piped-updater/json"
			}
			if scenario == "app-inspect" {
				e.failure = "GET /containers/piped/json"
			}
			if scenario == "storage" {
				old := e.containers[helperOldID]
				old.Mounts = nil
				e.containers[helperOldID] = old
			}
			if scenario == "unrelated" {
				old := e.containers[helperOldID]
				old.ID = helperNewID
				e.containers[helperOldID] = old
			}
			err := d.configureCompanionAgent(context.Background(), agent)
			if scenario == "inspect" || scenario == "app-inspect" || scenario == "storage" {
				if err == nil {
					t.Fatal("missing companion accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "no-journal":
				if err := os.Remove(d.pending); err != nil {
					t.Fatal(err)
				}
			case "invalid-journal":
				if err := os.WriteFile(d.pending, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "version":
				d.journal.Companion.OldVersion = "v0.9.0"
				if err := d.saveJournal(); err != nil {
					t.Fatal(err)
				}
			}
			err = agent.ready(context.Background())
			if scenario == "no-journal" || scenario == "old" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("unrelated readiness was acknowledged", scenario)
			}
		})
	}
}

func TestCompanionCompletionCannotUnlockAStaleOrUnverifiedUpdate(t *testing.T) {
	before := Version
	Version = "v1.0.0"
	t.Cleanup(func() { Version = before })
	for _, scenario := range []string{"malformed", "wrong-nonce", "worker-invalid", "worker-inspect", "pending", "pending-error", "unmanaged", "active", "helper-version", "app-error", "app-version", "success"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			agent := newAgent(d, d.options.Directory)
			if err := d.configureCompanionAgent(context.Background(), agent); err != nil {
				t.Fatal(err)
			}
			agent.waiting, agent.busy, agent.closing, agent.waitingNonce = true, true, true, d.journal.Nonce
			delete(e.containers, helperWorkerID)
			result := handoffResult{Worker: helperWorkerID, Nonce: d.journal.Nonce, HelperVersion: "v1.0.0", Status: Status{Managed: true, Current: "v1.0.1", Phase: "complete"}}
			switch scenario {
			case "wrong-nonce":
				result.Nonce = strings.Repeat("f", 32)
			case "worker-invalid":
				result.Worker = "bad"
			case "worker-inspect":
				e.failure = "GET /containers/" + helperWorkerID + "/json"
			case "unmanaged":
				result.Status.Managed = false
			case "active":
				result.Status.Phase = "checking"
			case "helper-version":
				result.HelperVersion = "v0.9.0"
			case "app-error":
				e.failure = "GET /containers/piped/archive"
			case "app-version":
				result.Status.Current = "v0.9.0"
			}
			if err := writeUpdateState(filepath.Dir(d.pending), "result.json", result); err != nil {
				t.Fatal(err)
			}
			if scenario != "pending" {
				if err := os.Remove(d.pending); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "pending-error" {
				if err := os.WriteFile(filepath.Join(filepath.Dir(d.pending), "blocked"), []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
				d.pending = filepath.Join(filepath.Dir(d.pending), "blocked", "update.json")
			}
			if scenario == "malformed" {
				if err := os.WriteFile(filepath.Join(filepath.Dir(d.pending), "result.json"), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := agent.synchronize(context.Background())
			if scenario == "success" {
				if err != nil || agent.waiting || agent.busy || agent.closing {
					t.Fatal("valid result did not reopen admission", err)
				}
				return
			}
			if !agent.waiting || !agent.closing {
				t.Fatal("unverified result reopened update admission", scenario)
			}
			if scenario != "pending" && scenario != "wrong-nonce" && err == nil {
				t.Fatal("invalid completed result was not rejected", scenario)
			}
		})
	}
}

func TestCompanionJournalAndCompletedWorkerValidation(t *testing.T) {
	for _, scenario := range []string{"old", "nonce", "compose", "companion", "missing-companion", "completed-nonce", "completed-worker"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			switch scenario {
			case "old":
				d.journal.Old = "bad"
			case "nonce":
				d.journal.Nonce = "bad"
			case "compose":
				d.composeDirectory = privateDirectory(t)
			case "companion":
				d.journal.Companion.Name = "wrong"
			case "missing-companion":
				d.journal.Companion = nil
			}
			if strings.HasPrefix(scenario, "completed-") {
				if err := os.Remove(d.pending); err != nil {
					t.Fatal(err)
				}
				result := handoffResult{Nonce: d.options.Handoff, Worker: helperWorkerID, WorkerImage: composeOldImage}
				if scenario == "completed-nonce" {
					result.Nonce = strings.Repeat("f", 32)
				} else {
					e.failure = "GET /containers/" + helperWorkerID + "/json"
				}
				if err := writeUpdateState(filepath.Dir(d.pending), "result.json", result); err != nil {
					t.Fatal(err)
				}
				if err := d.runHandoff(context.Background()); err == nil {
					t.Fatal("unrelated completed worker removed")
				}
				return
			}
			if err := d.saveJournal(); err != nil {
				t.Fatal(err)
			}
			if err := d.loadHandoff(); err == nil {
				t.Fatal("invalid worker journal accepted", scenario)
			}
		})
	}
}

func TestCompanionConfigAndReplacementPreserveOnlyAuthorizedState(t *testing.T) {
	d, e := authorizedHandoffFixture(t)
	if d.handoffNonce() != d.journal.Nonce {
		t.Fatal("transfer lost operation identity")
	}
	d.composeDirectory = "/fixture/project"
	if !strings.Contains(strings.Join(d.updaterArguments(false), " "), "--compose-directory /fixture/project") {
		t.Fatal("replacement lost project identity")
	}
	old := e.containers[helperOldID]
	old.Config["Labels"] = json.RawMessage(`null`)
	config, err := companionConfig(old, imageID, []string{"updater"}, d.journal.Nonce, false)
	if err != nil || config["Labels"].(map[string]string)["io.piped.update.companion"] != d.journal.Nonce {
		t.Fatal("unlabelled container lost operation ownership", err)
	}
	// Observe an Engine error after the retained companion was renamed, rather
	// than accepting it as evidence that no replacement exists.
	old.Name = "/piped-updater-previous-dddddddddddd"
	e.containers[helperOldID] = old
	e.failure = "GET /containers/piped-updater/json"
	if err := d.replaceCompanion(context.Background()); err == nil {
		t.Fatal("inspection failure treated as absence")
	}
	e.failure = ""
	replacement := containerFixture(t, helperNewID, "piped-updater", "", true)
	replacement.Image = imageID
	e.containers[helperNewID] = replacement
	d.journal.Companion.Replacement = candidateContainerID
	if err := d.replaceCompanion(context.Background()); err == nil {
		t.Fatal("changed replacement ID accepted")
	}
	delete(e.containers, helperNewID)
	old.Config["Labels"] = json.RawMessage(`[]`)
	e.containers[helperOldID] = old
	if err := d.replaceCompanion(context.Background()); err == nil {
		t.Fatal("malformed retained configuration cloned")
	}
}

func TestDockerCompanionOptionsFailBeforeEngineAccess(t *testing.T) {
	for _, o := range []DockerOptions{{Container: "piped", Companion: "piped"}, {Container: "piped", Companion: "bad/name"}, {Container: "piped", Companion: "piped-updater", Directory: "relative", StateDirectory: "/state"}, {Container: "piped", Companion: "piped-updater", Directory: "/data", StateDirectory: "relative"}, {Container: "piped", Handoff: strings.Repeat("a", 32)}, {Container: "piped", Companion: "piped-updater", Directory: "/data", StateDirectory: "/state", Handoff: "BAD"}} {
		if err := DockerUpdater(context.Background(), o); err == nil {
			t.Fatal("unsafe operator control reached engine", o)
		}
	}
}

func TestCompanionRecoveryStorageCannotDisappearOrEnterApplicationMounts(t *testing.T) {
	for _, scenario := range []string{"missing", "volume", "relative-source", "relative-destination", "unrelated", "app-bind", "app-volume", "app-parent", "invalid-app-source", "nested-private", "nested-exposed", "empty-source"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := companionFixture(t)
			helper := e.containers[helperOldID]
			state := filepath.Dir(d.pending)
			d.old = e.containers[oldContainerID]
			switch scenario {
			case "missing":
				helper.Mounts = nil
			case "volume":
				helper.Mounts[0].Type = "volume"
			case "relative-source":
				helper.Mounts[0].Source = "relative"
			case "relative-destination":
				helper.Mounts[0].Destination = "relative"
			case "unrelated":
				helper.Mounts[0].Destination = "/unrelated"
			case "app-bind", "app-volume":
				d.old.Mounts = []containerMount{{Type: map[string]string{"app-bind": "bind", "app-volume": "volume"}[scenario], Source: state, Destination: "/app"}}
			case "app-parent":
				d.old.Mounts = []containerMount{{Type: "bind", Source: filepath.Dir(state), Destination: "/app"}}
			case "invalid-app-source":
				d.old.Mounts = []containerMount{{Type: "bind", Source: "relative", Destination: "/app"}}
			case "nested-private", "nested-exposed":
				// Most specific container mount wins, regardless of inspect ordering.
				helper.Mounts = []containerMount{{Type: "bind", Source: "/private", Destination: state}, {Type: "bind", Source: "/app-data", Destination: filepath.Dir(state)}}
				d.old.Mounts = []containerMount{{Type: "bind", Source: "/app-data", Destination: "/app"}}
				if scenario == "nested-exposed" {
					helper.Mounts[0].Source = "/app-data/private"
				}
			case "empty-source":
				d.old.Mounts = []containerMount{{Type: "tmpfs", Destination: "/tmp"}}
			}
			err := d.companionStorage(helper)
			if scenario == "nested-private" || scenario == "empty-source" {
				if err != nil {
					t.Fatal("isolated persistent storage refused", err)
				}
				return
			}
			if err == nil {
				t.Fatal("unsafe recovery storage accepted", scenario)
			}
		})
	}
	// The ordinary preflight must enforce the same boundary before downtime.
	d, e := companionFixture(t)
	app := e.containers[oldContainerID]
	app.Mounts = []containerMount{{Type: "bind", Source: filepath.Dir(d.pending), Destination: "/app"}}
	e.containers[oldContainerID] = app
	if err := d.Prepare(preparedFixtureContext(t, context.Background(), d, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err == nil {
		t.Fatal("application-exposed recovery reached downtime")
	}
	for _, call := range e.calls {
		if strings.Contains(call, "/stop") {
			t.Fatal("unsafe storage stopped a service")
		}
	}
}
