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

func TestCompanionPrivateStateRejectsUnsafeAndMalformedFiles(t *testing.T) {
	for _, scenario := range []string{"missing-root", "missing", "directory", "symlink", "public", "oversized", "invalid", "trailing", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			directory := privateDirectory(t)
			path := filepath.Join(directory, "state.json")
			body := `{"nonce":"known"}`
			switch scenario {
			case "missing-root":
				directory = filepath.Join(directory, "absent")
			case "directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink("elsewhere", path); err != nil {
					t.Fatal(err)
				}
			case "invalid":
				body = "{"
			case "trailing":
				body += ` {}`
			case "unknown":
				body = `{"unexpected":true}`
			}
			if scenario != "missing-root" && scenario != "missing" && scenario != "directory" && scenario != "symlink" {
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				if scenario == "public" {
					if err := os.Chmod(path, 0644); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "oversized" {
					if err := os.Truncate(path, 16*1024*1024+1); err != nil {
						t.Fatal(err)
					}
				}
			}
			var state handoffReady
			if err := readUpdateState(directory, "state.json", &state); err == nil {
				t.Fatal("unsafe private state accepted", scenario)
			}
		})
	}
	directory := privateDirectory(t)
	if err := writeUpdateState(directory, "state.json", make(chan int)); err == nil {
		t.Fatal("unserializable state was published")
	}
	if err := writeUpdateState(filepath.Join(directory, "missing"), "state.json", handoffReady{}); err == nil {
		t.Fatal("missing state root was ignored")
	}
	if err := writeUpdateState(directory, "state.json", handoffReady{Nonce: "known"}); err != nil {
		t.Fatal(err)
	}
	var state handoffReady
	if err := readUpdateState(directory, "state.json", &state); err != nil || state.Nonce != "known" {
		t.Fatal("private state failed its round trip", state, err)
	}
}

func TestCompanionRecoveryIdentityAndOwnershipAreValidatedBeforeMutation(t *testing.T) {
	for _, scenario := range []string{"name", "old-id", "same-app", "old-image", "old-version", "current-version", "new-version", "worker-id", "replacement-id", "image", "worker-overlap", "replacement-overlap", "authorization", "committed", "phase"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := companionFixture(t)
			d.old = e.containers[oldContainerID]
			d.journal = dockerJournal{Old: oldContainerID, Nonce: strings.Repeat("1", 32)}
			if err := d.prepareCompanion(context.Background(), Release{Version: "v1.0.1"}, Metadata{Schema: strings.Repeat("a", 64), Version: "v1.0.0"}); err != nil {
				t.Fatal(err)
			}
			c := d.journal.Companion
			switch scenario {
			case "name":
				c.Name = "unrelated"
			case "old-id":
				c.Old = "bad"
			case "same-app":
				c.Old = oldContainerID
			case "old-image":
				c.OldImage = "latest"
			case "old-version":
				c.OldVersion = "development"
			case "current-version":
				c.CurrentVersion = "garbage"
			case "new-version":
				c.Version = "bad"
			case "worker-id":
				c.Worker = "bad"
			case "replacement-id":
				c.Replacement = "bad"
			case "image":
				c.Image = "latest"
			case "worker-overlap":
				c.Worker = c.Old
			case "replacement-overlap":
				c.Replacement = oldContainerID
			case "authorization":
				c.Authorized = true
			case "committed":
				c.Phase = "committed"
			case "phase":
				c.Phase = "unknown"
			}
			before := len(e.calls)
			if err := d.validateCompanionRecovery(); err == nil {
				t.Fatal("invalid recovery intent accepted", scenario)
			}
			if len(e.calls) != before {
				t.Fatal("journal validation mutated the engine")
			}
		})
	}
	d, _ := companionFixture(t)
	if err := d.validateCompanionRecovery(); err != nil {
		t.Fatal(err)
	}
}

func TestCompanionPreparationRejectsUnsafeTargetsWithoutDowntime(t *testing.T) {
	for _, scenario := range []string{"inspect", "stopped", "name", "same-id", "ports", "remove", "bad-remove", "image", "archive", "schema", "helper-labels", "app-labels", "project"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := companionFixture(t)
			helper := e.containers[helperOldID]
			switch scenario {
			case "inspect":
				e.failure = "GET /containers/piped-updater/json"
			case "stopped":
				helper.State.Running = false
			case "name":
				helper.Name = "/unrelated"
			case "same-id":
				helper.ID = oldContainerID
			case "ports":
				helper.NetworkSettings.Ports = map[string][]containerPortBinding{"8080/tcp": {{HostIP: "127.0.0.1", HostPort: "32841"}}}
			case "remove":
				helper.HostConfig["AutoRemove"] = json.RawMessage(`true`)
			case "bad-remove":
				helper.HostConfig["AutoRemove"] = json.RawMessage(`[]`)
			case "image":
				helper.Image = "bad"
			case "archive":
				e.failure = "GET /containers/" + helperOldID + "/archive"
			case "schema":
				e.responses = map[string]string{"GET /containers/" + helperOldID + "/archive": archiveMetadata(t, Metadata{Version: "v1.0.0", Schema: strings.Repeat("b", 64)})}
			default:
				d.composeDirectory = composeDirectoryFixture(t)
				app := e.containers[oldContainerID]
				app.Config["Labels"] = json.RawMessage(`{"com.docker.compose.project":"homelab"}`)
				helper.Config["Labels"] = json.RawMessage(`{"com.docker.compose.project":"wrong"}`)
				if scenario == "helper-labels" {
					helper.Config["Labels"] = json.RawMessage(`[]`)
				}
				if scenario == "app-labels" {
					app.Config["Labels"] = json.RawMessage(`[]`)
				}
				e.containers[oldContainerID] = app
			}
			e.containers[helperOldID] = helper
			if err := d.Prepare(preparedFixtureContext(t, context.Background(), d, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err == nil {
				t.Fatal("unsafe companion was accepted", scenario)
			}
			for _, call := range e.calls {
				if strings.Contains(call, "/stop") {
					t.Fatal("unsafe preparation stopped a container", call)
				}
			}
		})
	}
}

func TestUpdaterClientKeepsFollowingTheCompanionDuringSocketHandoff(t *testing.T) {
	directory := privateDirectory(t)
	expected := Status{Current: "v1.0.1", Managed: true, Phase: "checking", Message: "Updating the updater companion."}
	if err := writeUpdateState(directory, progressName, expected); err != nil {
		t.Fatal(err)
	}
	client := NewClient(directory, "v1.0.1")
	client.client.Transport = transportFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("socket is transferring") })
	actual, err := client.Status(context.Background())
	if err != nil || actual != expected {
		t.Fatal("UI lost the active update during companion replacement", actual, err)
	}
}

type transferredDeployment struct{ deploymentFixture }

func (*transferredDeployment) Healthy(context.Context, string) error { return errHandoff }
func (*transferredDeployment) handoffNonce() string                  { return strings.Repeat("4", 32) }

func TestOriginalAgentDoesNotRollbackOrAdmitUpdatesAfterHandoff(t *testing.T) {
	target := &transferredDeployment{}
	agent := newTestAgent(t, target)
	agent.apply(context.Background(), Release{Version: "v1.0.1"})
	if agent.snapshot().Phase != "checking" || !agent.waiting || !agent.closing || agent.waitingNonce != strings.Repeat("4", 32) {
		t.Fatal("handoff did not retain serialized ownership", agent.snapshot())
	}
	for _, call := range target.calls {
		if call == "rollback" {
			t.Fatal("original agent raced its handoff worker")
		}
	}
	if agent.start(context.Background(), "v1.0.1") {
		t.Fatal("another update entered during handoff")
	}
	if err := agent.check(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateAgentReadinessAndSynchronizationFailuresStayVisible(t *testing.T) {
	agent := newAgent(&deploymentFixture{}, privateDirectory(t))
	handler := agent.handler(context.Background())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("GET", "/ready", nil))
	if response.Code != 200 {
		t.Fatal(response.Code)
	}
	agent.ready = func(context.Context) error { return errors.New("private failure") }
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("GET", "/ready", nil))
	if response.Code != 503 || strings.Contains(response.Body.String(), "private failure") {
		t.Fatal("readiness failure leaked private details", response)
	}
	agent.synchronize = func(context.Context) error { return errors.New("private failure") }
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("GET", "/status", nil))
	if response.Code != 503 || strings.Contains(response.Body.String(), "private failure") {
		t.Fatal("handoff failure was hidden or disclosed", response)
	}
}
