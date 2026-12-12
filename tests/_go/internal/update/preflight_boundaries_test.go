package update

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnauthenticatedUpdateInputsCannotDownloadOrInspectDocker(t *testing.T) {
	requests := 0
	client := fixtureHTTP(t, func(*http.Request) (int, string) { requests++; return 500, "unexpected request" })
	if _, err := verifiedAsset(context.Background(), client, "v1.0.1", "piped-amd64", 256<<20); err == nil {
		t.Fatal("unsigned asset accepted")
	}
	target := dockerFixture(t, func(*http.Request) (int, string) { requests++; return 500, "unexpected engine request" })
	if err := target.Prepare(context.Background(), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err == nil {
		t.Fatal("unsigned image preparation accepted")
	}
	if requests != 0 {
		t.Fatal("missing provenance triggered external operations", requests)
	}
	if _, err := os.Stat(target.pending); !os.IsNotExist(err) {
		t.Fatal("unverified input created recovery state", err)
	}
}

func TestDockerImageIdentityAndOwnershipFailuresCannotCauseDowntime(t *testing.T) {
	for _, scenario := range []string{"digest disagreement", "malformed ownership ledger"} {
		t.Run(scenario, func(t *testing.T) {
			target, engine := companionFixture(t)
			if scenario == "digest disagreement" {
				engine.responses = map[string]string{"GET /images/" + composeNewDigest + "/json": `{"Id":"` + imageID + `","RepoDigests":["` + composeOldDigest + `"]}`}
			} else if err := os.WriteFile(filepath.Join(filepath.Dir(target.pending), imageCacheName), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx := preparedFixtureContext(t, context.Background(), target, "v1.0.1")
			if err := target.Prepare(ctx, Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err == nil {
				t.Fatal("failed image identity/ownership accepted")
			}
			for _, call := range engine.calls {
				if strings.Contains(call, "/stop") || strings.Contains(call, "/rename") || call == "POST /containers/create" || strings.HasPrefix(call, "DELETE /images/") {
					t.Fatal("preflight failure disturbed deployment", call)
				}
			}
			old, ok := engine.current(oldContainerID)
			if !ok || old.Name != "/piped" || !old.State.Running {
				t.Fatal("preflight failure changed running application")
			}
			if _, err := os.Stat(target.pending); !os.IsNotExist(err) {
				t.Fatal("failed preflight retained an active journal", err)
			}
		})
	}
}

func blockJournalRemoval(t *testing.T, path string) func() {
	t.Helper()
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(path, "operator-owned")
	if err := os.WriteFile(blocker, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if data, err := os.ReadFile(blocker); err != nil || string(data) != "preserve" {
			t.Fatal("journal failure destroyed unrelated data", err)
		}
		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDockerRollbackAndHandoffReportJournalRemovalFailureAndRemainRepeatable(t *testing.T) {
	t.Run("rollback", func(t *testing.T) {
		old := containerFixture(t, oldContainerID, "piped", "", true)
		requests := 0
		target := dockerFixture(t, func(request *http.Request) (int, string) {
			requests++
			if request.Method == "GET" && (strings.HasSuffix(request.URL.Path, "/piped/json") || strings.HasSuffix(request.URL.Path, "/"+oldContainerID+"/json")) {
				return 200, encodeFixture(t, old)
			}
			t.Error("unexpected rollback operation", request.Method, request.URL.Path)
			return 500, "unexpected"
		})
		target.journal = dockerJournal{Old: oldContainerID}
		unblock := blockJournalRemoval(t, target.pending)
		if err := target.Rollback(context.Background()); err == nil {
			t.Fatal("rollback acknowledged failed journal removal")
		}
		if requests != 2 {
			t.Fatal("failed rollback proceeded into image cleanup", requests)
		}
		unblock()
		if err := target.Rollback(context.Background()); err != nil {
			t.Fatal("rollback could not retry journal cleanup", err)
		}
	})
	t.Run("companion completion", func(t *testing.T) {
		target, _ := authorizedHandoffFixture(t)
		unblock := blockJournalRemoval(t, target.pending)
		if err := target.finishHandoff(context.Background(), "complete", "Complete.", "v1.0.1"); err == nil {
			t.Fatal("handoff acknowledged failed journal removal")
		}
		var receipt handoffResult
		if err := readUpdateState(filepath.Dir(target.pending), "result.json", &receipt); err != nil || receipt.Status.Phase != "complete" {
			t.Fatal("cleanup failure lost durable outcome", err)
		}
		var status Status
		data, err := os.ReadFile(filepath.Join(target.options.Directory, progressName))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &status); err != nil || status.Phase != "complete" {
			t.Fatal("cleanup failure lost UI progress", err)
		}
		unblock()
		if err := target.finishHandoff(context.Background(), "complete", "Complete.", "v1.0.1"); err != nil {
			t.Fatal("handoff cleanup could not be repeated", err)
		}
	})
}
