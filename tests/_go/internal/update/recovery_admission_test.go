package update

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"piped/internal/capacity"
)

func TestFailedRecoveryBlocksAnotherUpdateBeforeAnyDeploymentCall(t *testing.T) {
	for _, scenario := range []string{"abort", "rollback"} {
		t.Run(scenario, func(t *testing.T) {
			guard := &updateCapacity{}
			var target deployment
			var fixture *deploymentFixture
			if scenario == "abort" {
				value := &capacityDeployment{guard: guard, deploymentFixture: deploymentFixture{fail: "abort"}}
				target, fixture = value, &value.deploymentFixture
			} else {
				fixture = &deploymentFixture{fail: "healthy", recoveryFail: true}
				target = fixture
			}
			agent := newTestAgent(t, target)
			agent.checker.client = fixtureHTTP(t, func(*http.Request) (int, string) { return http.StatusOK, `[{"tag_name":"v1.0.1"}]` })
			agent.status.Available = Release{Version: "v1.0.1"}
			agent.apply(capacity.WithMonitor(context.Background(), guard), Release{Version: "v1.0.1"})
			if status := agent.snapshot(); status.Phase != "failed" || fixture.calls[len(fixture.calls)-1] != scenario {
				t.Fatal("fixture did not reach failed recovery", status, fixture.calls)
			}
			before := append([]string(nil), fixture.calls...)
			guard.limited = false
			statusResponse := httptest.NewRecorder()
			agent.handler(context.Background()).ServeHTTP(statusResponse, httptest.NewRequest(http.MethodGet, "/status", nil))
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(`{"version":"v1.0.1"}`))
			agent.handler(context.Background()).ServeHTTP(response, request)
			agent.wg.Wait()
			if statusResponse.Code != http.StatusOK || response.Code != http.StatusConflict || !reflect.DeepEqual(fixture.calls, before) || agent.snapshot().Available.Version != "" {
				t.Fatalf("failed recovery reopened update admission: status=%d before=%v after=%v", response.Code, before, fixture.calls)
			}
		})
	}
}

func TestPendingNativeRecoveryCannotReplaceItsRetainedExecutable(t *testing.T) {
	native := nativeFixture(t)
	previous := executableFixture(t, native.previous, "v0.9.0", strings.Repeat("a", 64))
	const intent = "retained recovery intent"
	if err := os.WriteFile(native.pending, []byte(intent), 0600); err != nil {
		t.Fatal(err)
	}
	stageFixture(t, native, "v1.0.1", strings.Repeat("a", 64))
	ctx := preparedFixtureContext(t, context.Background(), native, "v1.0.1")
	err := native.Prepare(ctx, Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)})
	retained, readErr := os.ReadFile(native.previous)
	journal, journalErr := os.ReadFile(native.pending)
	if err == nil || readErr != nil || journalErr != nil || !bytes.Equal(retained, previous) || string(journal) != intent {
		t.Fatalf("new preparation changed active recovery material: prepare=%v retained=%v journal=%v", err, bytes.Equal(retained, previous), string(journal) == intent)
	}
}

func TestPendingDockerRecoveryCannotChangeItsInMemoryJournalOrContactTheEngine(t *testing.T) {
	docker, engine := companionFixture(t)
	docker.journal = dockerJournal{Old: oldContainerID, Nonce: strings.Repeat("e", 32)}
	before := docker.journal
	if err := docker.saveJournal(); err != nil {
		t.Fatal(err)
	}
	ctx := preparedFixtureContext(t, context.Background(), docker, "v1.0.1")
	err := docker.Prepare(ctx, Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)})
	if err == nil || !reflect.DeepEqual(docker.journal, before) || len(engine.calls) != 0 {
		t.Fatalf("new preparation touched pending recovery: prepare=%v preserved=%v engine calls=%v", err, reflect.DeepEqual(docker.journal, before), engine.calls)
	}
}
