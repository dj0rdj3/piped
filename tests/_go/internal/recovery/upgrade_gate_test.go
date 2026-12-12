package recovery

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"piped/internal/store"
)

func TestUpgradeGateErrorsNeverOpenWrites(t *testing.T) {
	for _, scenario := range []string{"missing state", "corrupt state", "different operation", "different source", "different target", "database unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			envFile, settings, document, root, state, _ := preparedUpgrade(t)
			ctx, gate, err := UpgradeStartup(context.Background(), envFile, state.Target)
			if err != nil {
				t.Fatal(err)
			}
			db, err := store.OpenDatabase(ctx, upgradeStoreConfig(settings))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			switch scenario {
			case "missing state":
				if err := root.Remove("current"); err != nil {
					t.Fatal(err)
				}
			case "corrupt state":
				if err := root.WriteFile("current", []byte("unreadable encrypted operation"), 0600); err != nil {
					t.Fatal(err)
				}
			default:
				switch scenario {
				case "different operation":
					state.ID = strings.Repeat("5", 64)
				case "different source":
					state.Source = "v0.9.0"
				case "different target":
					state.Target = "v1.0.1"
				case "database unavailable":
					state.Phase = "committed"
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
				}
				if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
					t.Fatal(err)
				}
			}
			bounded, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			if err := gate.Wait(bounded, db); err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("unreadable, changed or unavailable recovery state was not rejected promptly", scenario, err)
			}
			if gate.AllowRequest("POST", "/api/v1/jobs", "") || gate.AllowRequest("GET", "/api/ready", "") {
				t.Fatal("a failed commit waiter authorized client work", scenario)
			}
		})
	}
}

func TestClosedUpgradeHistoryAllowsLaterConfigurationChanges(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(map[bool]string{false: "committed update", true: "completed rollback"}[rollback], func(t *testing.T) {
			envFile, settings, _, _, state, ctx := preparedUpgrade(t)
			version := state.Target
			if rollback {
				if err := RollbackUpgrade(ctx, envFile); err != nil {
					t.Fatal(err)
				}
				version = state.Source
			}
			if err := CommitUpgrade(ctx, envFile, version); err != nil {
				t.Fatal(err)
			}
			document, err := os.ReadFile(envFile)
			if err != nil {
				t.Fatal(err)
			}
			defer clear(document)
			changed := bytes.Replace(document, []byte("PIPED_LOG_RETENTION_DAYS=30\n"), []byte("PIPED_LOG_RETENTION_DAYS=8\n"), 1)
			defer clear(changed)
			if bytes.Equal(changed, document) {
				t.Fatal("configuration fixture did not change its effective setting")
			}
			if err := os.WriteFile(envFile, changed, 0600); err != nil {
				t.Fatal(err)
			}
			ordinary := context.Background()
			resumed, gate, err := UpgradeStartup(ordinary, envFile, version)
			if err != nil || resumed != ordinary || !gate.AllowRequest("POST", "/api/v1/jobs", "") {
				t.Fatal("closed history prevented an ordinary configuration change", err)
			}
			if probe, err := UpgradeProbe(envFile); err != nil || probe != "" {
				t.Fatal("closed history stopped public readiness after a setting change", err)
			}
			if err := PrepareUpgrade(ordinary, envFile, version, "v1.0.1", state.TargetSchema); err != nil {
				t.Fatal("a later update could not retain earlier history after a configuration change", err)
			}
			if _, err := os.Stat(filepath.Join(settings.DataDirectory, upgradeDirectory, state.ID+".piped-backup")); err != nil {
				t.Fatal("later configuration change discarded the previous verified archive", err)
			}
			if err := RollbackUpgrade(ordinary, envFile); err != nil {
				t.Fatal(err)
			}
			if err := CommitUpgrade(ordinary, envFile, version); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUpgradeGateRequiresDurableMarkerAndSQLReleaseBeforeClientWrites(t *testing.T) {
	envFile, settings, document, root, state, _ := preparedUpgrade(t)
	ctx, gate, err := UpgradeStartup(context.Background(), envFile, state.Target)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenDatabase(ctx, upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal("candidate lost its private migration capability", err)
	}
	defer db.Close()
	owner, err := db.AcquireExecutionOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	probe, err := UpgradeProbe(envFile)
	if err != nil || probe != state.ID {
		t.Fatal("local readiness probe could not identify its checkpoint", err)
	}
	for _, request := range []struct{ method, path string }{{"POST", "/api/jobs"}, {"POST", "/api/v1/jobs"}, {"POST", "/api/auth/login"}, {"DELETE", "/api/users/1"}, {"GET", "/api/runs/id/hosts/host/terminal"}, {"GET", "/api/ready"}, {"GET", "/mcp"}, {"POST", "/mcp"}} {
		if gate.AllowRequest(request.method, request.path, "") {
			t.Fatal("uncommitted candidate admitted a client request", request)
		}
	}
	for _, path := range []string{"/", "/assets/app.js", "/api/auth/me", "/api/update", "/api/health"} {
		if !gate.AllowRequest("GET", path, "") {
			t.Fatal("update progress or static UI became unavailable", path)
		}
	}
	if !gate.AllowRequest("GET", "/api/ready", probe) || gate.AllowRequest("GET", "/api/ready", "another-checkpoint") {
		t.Fatal("temporary readiness challenge was not enforced")
	}
	state.Phase = "committed"
	if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	if err := gate.Wait(bounded, db); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a marker alone reopened writes before SQL guard release", err)
	}
	if gate.AllowRequest("POST", "/api/jobs", "") || gate.AllowRequest("GET", "/api/ready", "") {
		t.Fatal("candidate opened writes while its SQL guard was still active")
	}
	if err := CommitUpgrade(ctx, envFile, state.Target); err != nil {
		t.Fatal("commit could not finish while the candidate owned execution", err)
	}
	if probe, err := UpgradeProbe(envFile); err != nil || probe != "" {
		t.Fatal("committed healthcheck still bypassed ordinary public readiness", err)
	}
	if err := gate.Wait(ctx, db); err != nil {
		t.Fatal(err)
	}
	if !gate.AllowRequest("POST", "/api/jobs", "") || !gate.AllowRequest("GET", "/api/ready", "") {
		t.Fatal("committed candidate kept ordinary clients closed")
	}
}

func TestUpgradeGateRejectsWrongVersionSchemaAndUnfinishedRestore(t *testing.T) {
	envFile, settings, document, root, original, _ := preparedUpgrade(t)
	if _, _, err := UpgradeStartup(context.Background(), envFile, original.Source); err == nil {
		t.Fatal("previous version entered the candidate's checkpoint")
	}
	for _, scenario := range []string{"schema", "creating", "restoring"} {
		state := original
		if scenario == "schema" {
			state.TargetSchema = strings.Repeat("0", 64)
		} else {
			state.Phase = scenario
		}
		if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
			t.Fatal(err)
		}
		if _, _, err := UpgradeStartup(context.Background(), envFile, state.Target); err == nil {
			t.Fatal("unsafe startup was admitted", scenario)
		}
	}
	if err := writeUpgradeState(root, "current", settings, document, original); err != nil {
		t.Fatal(err)
	}
	if err := RollbackUpgrade(context.Background(), envFile); err != nil {
		t.Fatal(err)
	}
	ctx, gate, err := UpgradeStartup(context.Background(), envFile, original.Source)
	if err != nil || gate.AllowRequest("POST", "/api/jobs", "") {
		t.Fatal("restored version did not retain its startup gate", err)
	}
	db, err := store.OpenDatabase(ctx, upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := CommitUpgrade(ctx, envFile, original.Source); err != nil {
		t.Fatal(err)
	}
	if err := gate.Wait(ctx, db); err != nil || !gate.AllowRequest("POST", "/api/jobs", "") {
		t.Fatal("restored version could not finish recovery", err)
	}
}

func TestUpgradeGateLeavesOrdinaryInstallationsUnchangedAndHonorsCancellation(t *testing.T) {
	envFile, _ := installation(t)
	original := context.Background()
	ctx, gate, err := UpgradeStartup(original, envFile, "v1.0.0-beta7")
	if err != nil || ctx != original || !gate.AllowRequest("POST", "/api/jobs", "") {
		t.Fatal("ordinary startup was blocked by a nonexistent checkpoint", err)
	}
	if err := gate.Wait(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if probe, err := UpgradeProbe(envFile); err != nil || probe != "" {
		t.Fatal("ordinary healthcheck acquired an unnecessary probe", err)
	}
	envFile, _, _, _, state, _ := preparedUpgrade(t)
	ctx, gate, err = UpgradeStartup(context.Background(), envFile, state.Target)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := gate.Wait(cancelled, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled gate waiter remained active", err)
	}
	if gate.AllowRequest("POST", "/api/jobs", "") {
		t.Fatal("cancellation reopened an uncommitted candidate")
	}
}
