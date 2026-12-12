package update

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/recovery"
)

func TestCompanionRollbackRefusesCommittedWritesBeforeChangingServices(t *testing.T) {
	d, engine := authorizedHandoffFixture(t)
	engine.checkpoint.Phase = "committed"
	before := make(map[string]string)
	for _, id := range []string{oldContainerID, newContainerID, helperOldID, helperWorkerID} {
		info, found := engine.current(id)
		if !found {
			t.Fatal("fixture is missing a retained service", id)
		}
		before[id] = encodeFixture(t, info)
	}
	if err := d.rollbackHandoff(context.Background(), true); !errors.Is(err, recovery.ErrUpgradeCommitted) {
		t.Fatal("rollback crossed the irreversible SQL commitment", err)
	}
	for id, original := range before {
		info, found := engine.current(id)
		if !found || encodeFixture(t, info) != original {
			t.Fatal("committed rollback refusal changed a service", id)
		}
	}
	if engine.checkpoint.Phase != "committed" || d.journal.Companion.Phase != "handoff" {
		t.Fatal("refused rollback rewrote the durable update direction")
	}
	if _, err := os.Stat(d.pending); err != nil {
		t.Fatal("refused rollback discarded recovery authority", err)
	}
}

func TestCompanionReconcilesCommittedSQLWithoutRevertingEitherService(t *testing.T) {
	for _, scenario := range []string{"lost commit reply", "lost phase publication", "commit phase publication"} {
		t.Run(scenario, func(t *testing.T) {
			d, engine := authorizedHandoffFixture(t)
			probe := *d
			helperProbeFixture(t, &probe, engine)
			retained := d.pending
			ctx := context.Background()
			if scenario == "lost phase publication" {
				if err := d.replaceCompanion(ctx); err != nil {
					t.Fatal(err)
				}
				if err := d.commitContainerCheckpoint(ctx, d.journal.Companion.Version); err != nil {
					t.Fatal(err)
				}
			}
			failure := errors.New("synthetic lost SQL commit acknowledgement")
			lost := false
			base := d.client.Transport
			d.client.Transport = transportFunc(func(request *http.Request) (*http.Response, error) {
				response, err := base.RoundTrip(request)
				engine.mu.Lock()
				execution := append([]string(nil), engine.execution...)
				phase := engine.checkpoint.Phase
				engine.mu.Unlock()
				commit := len(execution) == 4 && execution[1] == "update-checkpoint" && execution[3] == "commit"
				if scenario == "lost commit reply" && !lost && err == nil && strings.HasSuffix(request.URL.Path, "/start") && strings.Contains(request.URL.Path, "/exec/") && commit {
					lost = true
					response.Body.Close()
					return nil, failure
				}
				if scenario == "commit phase publication" && !lost && err == nil && request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/json") && strings.Contains(request.URL.Path, "/exec/") && len(execution) == 2 && execution[1] == "healthcheck" && phase == "committed" {
					lost = true
					d.pending = filepath.Join(retained, "absent", "update.json")
				}
				return response, err
			})
			operationErr := d.completeHandoff(ctx)
			if scenario == "lost commit reply" || scenario == "commit phase publication" {
				if !lost || operationErr == nil || d.journal.Companion.Phase != "committed" || engine.checkpoint.Phase != "committed" {
					t.Fatal("lost commit reply changed the irreversible database decision", lost, d.journal.Companion.Phase, engine.checkpoint.Phase, operationErr)
				}
				if scenario == "lost commit reply" && !errors.Is(operationErr, failure) {
					t.Fatal("lost commit response was not propagated", operationErr)
				}
				for _, id := range []string{oldContainerID, helperOldID, newContainerID, helperNewID} {
					if _, found := engine.current(id); !found {
						t.Fatal("uncertain commit discarded a retained service before reconciliation", id)
					}
				}
				d.pending, d.client.Transport = retained, base
				var durable dockerJournal
				if err := readUpdateState(filepath.Dir(retained), filepath.Base(retained), &durable); err != nil {
					t.Fatal("failed commitment lost the earlier durable journal", err)
				}
				d.journal = durable
				if err := d.completeHandoff(ctx); err != nil {
					t.Fatal("committed SQL could not finish idempotent cleanup", err)
				}
			} else if operationErr != nil || d.journal.Companion.Phase != "committed" {
				t.Fatal("durable SQL commit did not repair the unpublished companion phase", operationErr)
			}
			app, appFound := engine.current("piped")
			helper, helperFound := engine.current("piped-updater")
			if !appFound || !helperFound || app.ID != newContainerID || helper.ID != helperNewID || !app.State.Running || !helper.State.Running || engine.checkpoint.Phase != "committed" {
				t.Fatal("commit reconciliation reverted or stopped an updated service")
			}
			for _, id := range []string{oldContainerID, helperOldID} {
				if _, found := engine.current(id); found {
					t.Fatal("finished commit retained a stopped backup container", id)
				}
			}
			var result handoffResult
			if err := readUpdateState(filepath.Dir(d.pending), "result.json", &result); err != nil || result.Status.Phase != "complete" {
				t.Fatal("reconciled commit lost its UI completion receipt", result.Status.Phase, err)
			}
		})
	}
}

func TestCompanionCannotChooseRollbackWhenCommitStatusIsUnavailable(t *testing.T) {
	d, engine := authorizedHandoffFixture(t)
	engine.failure = "GET /containers/" + helperOldID + "/json"
	base := d.client.Transport
	inspections := 0
	reached := false
	d.client.Transport = transportFunc(func(request *http.Request) (*http.Response, error) {
		if strings.HasSuffix(request.URL.Path, "/containers/piped/json") {
			inspections++
			if inspections == 2 {
				reached = true
				return nil, errors.New("synthetic lost database decision probe")
			}
		}
		return base.RoundTrip(request)
	})
	if err := d.completeHandoff(context.Background()); err == nil || !reached || d.journal.Companion.Phase != "handoff" {
		t.Fatal("uncertain database decision permitted rollback or completion", reached, err)
	}
	if engine.checkpoint.Phase != "ready" {
		t.Fatal("uncertain probe changed database recovery direction", engine.checkpoint.Phase)
	}
	if _, found := engine.current(oldContainerID); !found {
		t.Fatal("failed decision probe discarded the original application")
	}
	if _, err := os.Stat(d.pending); err != nil {
		t.Fatal("failed decision probe discarded recovery authority", err)
	}
}

func TestCompanionRollbackCallersKeepTheSourceFencedUntilCommit(t *testing.T) {
	for _, scenario := range []string{"application inspection", "source commit"} {
		t.Run(scenario, func(t *testing.T) {
			d, engine := authorizedHandoffFixture(t)
			if err := d.replaceCompanionWithFixture(t, engine); err != nil {
				t.Fatal(err)
			}
			failure := errors.New("synthetic source recovery failure")
			reached, helperRestored := false, false
			base := d.client.Transport
			d.client.Transport = transportFunc(func(request *http.Request) (*http.Response, error) {
				path := strings.TrimPrefix(request.URL.Path, "/v1.57")
				key := request.Method + " " + path
				if scenario == "application inspection" && helperRestored && key == "GET /containers/"+oldContainerID+"/json" {
					reached = true
					return nil, failure
				}
				engine.mu.Lock()
				execution := append([]string(nil), engine.execution...)
				container := engine.executionContainer
				engine.mu.Unlock()
				if scenario == "source commit" && request.Method == http.MethodPost && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/start") && len(execution) == 4 && execution[1] == "update-checkpoint" && container == oldContainerID {
					reached = true
					return nil, failure
				}
				response, err := base.RoundTrip(request)
				if err == nil && key == "POST /containers/"+helperOldID+"/start" {
					helperRestored = true
				}
				return response, err
			})
			if err := d.rollbackHandoff(context.Background(), false); !reached || !errors.Is(err, failure) {
				t.Fatal("companion rollback acknowledged an incomplete source recovery", reached, err)
			}
			wantPhase := "rollback_pending"
			if scenario == "source commit" {
				wantPhase = "restored"
			}
			if d.journal.Companion.Phase != "rolling_back" || engine.checkpoint.Phase != wantPhase {
				t.Fatal("failed source recovery lost its durable direction", d.journal.Companion.Phase, engine.checkpoint.Phase)
			}
			if _, err := os.Stat(d.pending); err != nil {
				t.Fatal("failed source recovery discarded its private journal", err)
			}
			d.client.Transport = base
			if err := d.rollbackHandoff(context.Background(), false); err != nil {
				t.Fatal("retained source recovery could not finish after retry", err)
			}
			app, appFound := engine.current("piped")
			helper, helperFound := engine.current("piped-updater")
			if !appFound || !helperFound || app.ID != oldContainerID || helper.ID != helperOldID || !app.State.Running || !helper.State.Running || engine.checkpoint.Phase != "rolled_back" {
				t.Fatal("retried source recovery lost the original service pair or SQL decision")
			}
		})
	}
}
