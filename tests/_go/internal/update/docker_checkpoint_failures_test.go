package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"piped/internal/recovery"
)

func TestDockerCheckpointCallersRetainAuthorityAcrossFailedPrerequisites(t *testing.T) {
	for _, scenario := range []string{"start inspection", "start decision", "candidate commit", "source commit", "committed rollback", "restore start", "source inspection", "source readiness"} {
		t.Run(scenario, func(t *testing.T) {
			d, engine := companionFixture(t)
			d.options.Companion = ""
			preparePair(t, d)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if strings.HasPrefix(scenario, "start ") {
				app := engine.containers[newContainerID]
				app.State.Running, app.State.Status = false, "exited"
				engine.containers[newContainerID] = app
				engine.failure = "GET /containers/piped/json"
				if scenario == "start decision" {
					engine.failure = "GET /containers/" + strings.Repeat("f", 64) + "/logs"
				}
			}
			if scenario == "committed rollback" {
				if err := d.commitContainerCheckpoint(ctx, "v1.0.1"); err != nil {
					t.Fatal(err)
				}
			}
			failure := errors.New("synthetic checkpoint prerequisite failure")
			reached, restored := false, false
			base := d.client.Transport
			d.client.Transport = transportFunc(func(request *http.Request) (*http.Response, error) {
				path := strings.TrimPrefix(request.URL.Path, "/v1.57")
				key := request.Method + " " + path
				engine.mu.Lock()
				execution := append([]string(nil), engine.execution...)
				container, phase := engine.executionContainer, engine.checkpoint.Phase
				info := engine.containers[strings.Repeat("f", 64)]
				command := append([]byte(nil), info.Config["Cmd"]...)
				engine.mu.Unlock()
				if strings.HasPrefix(scenario, "start ") && key == engine.failure {
					reached = true
				}
				if scenario == "source inspection" && restored && key == "GET /containers/"+oldContainerID+"/json" {
					reached = true
					return nil, failure
				}
				maintenanceStart := key == "POST /containers/"+strings.Repeat("f", 64)+"/start"
				var arguments []string
				if maintenanceStart {
					if err := json.Unmarshal(command, &arguments); err != nil {
						t.Error("maintenance fixture lost its command", err)
						return nil, err
					}
				}
				restore := maintenanceStart && len(arguments) >= 3 && arguments[2] == "restore"
				if scenario == "restore start" && restore {
					reached = true
					return nil, failure
				}
				execStart := request.Method == http.MethodPost && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/start")
				if execStart && len(execution) >= 2 {
					commit := execution[1] == "update-checkpoint"
					if scenario == "candidate commit" && commit && container == newContainerID || scenario == "source commit" && commit && container == oldContainerID {
						reached = true
						return nil, failure
					}
					if scenario == "source readiness" && execution[1] == "healthcheck" && container == oldContainerID && phase == "restored" {
						reached = true
						cancel()
						return nil, failure
					}
				}
				response, err := base.RoundTrip(request)
				if restore && err == nil {
					restored = true
				}
				return response, err
			})
			var operationErr error
			switch scenario {
			case "start inspection", "start decision":
				operationErr = d.Start(ctx)
			case "candidate commit":
				operationErr = d.Healthy(ctx, "v1.0.1")
			case "source commit":
				operationErr = d.Rollback(ctx)
			default:
				operationErr = d.rollbackApplication(ctx)
			}
			if scenario == "committed rollback" {
				reached = errors.Is(operationErr, recovery.ErrUpgradeCommitted)
			}
			if !reached || operationErr == nil {
				t.Fatal("container caller crossed a failed checkpoint prerequisite", reached, operationErr)
			}
			if _, err := os.Stat(d.pending); err != nil {
				t.Fatal("failed checkpoint caller discarded its recovery journal", err)
			}
			if _, found := engine.current(oldContainerID); !found {
				t.Fatal("failed checkpoint caller retired the original application")
			}
			wantPhase := "ready"
			switch scenario {
			case "committed rollback":
				wantPhase = "committed"
			case "restore start":
				wantPhase = "rollback_pending"
			case "source commit", "source inspection", "source readiness":
				wantPhase = "restored"
			}
			if engine.checkpoint.Phase != wantPhase {
				t.Fatal("failed caller changed the durable database decision", engine.checkpoint.Phase, wantPhase)
			}
			d.client.Transport, engine.failure = base, ""
			wantContainer, completed := oldContainerID, "rolled_back"
			if strings.HasPrefix(scenario, "start ") || scenario == "candidate commit" || scenario == "committed rollback" {
				wantContainer, completed = newContainerID, "committed"
				if err := d.Start(context.Background()); err != nil {
					t.Fatal("retained candidate could not restart after prerequisite recovery", err)
				}
				if err := d.Healthy(context.Background(), "v1.0.1"); err != nil {
					t.Fatal("retained candidate could not finish commit", err)
				}
			} else if err := d.Rollback(context.Background()); err != nil {
				t.Fatal("retained source could not finish rollback", err)
			}
			app, found := engine.current("piped")
			if !found || app.ID != wantContainer || !app.State.Running || engine.checkpoint.Phase != completed {
				t.Fatal("retry lost the selected application or database decision", app.ID, engine.checkpoint.Phase)
			}
		})
	}
}
