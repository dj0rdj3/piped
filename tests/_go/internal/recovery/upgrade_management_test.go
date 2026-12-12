package recovery

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/config"
)

func TestUpgradeManagementRefusesUnsafeOrBusyInstallationState(t *testing.T) {
	for _, action := range []string{"prepare", "rollback", "rollback intent", "commit", "probe", "startup"} {
		for _, scenario := range []string{"configuration", "private directory", "lock", "staging cleanup", "current state"} {
			if (action == "probe" || action == "startup") && (scenario == "lock" || scenario == "staging cleanup") {
				continue // Reading readiness does not take the maintenance lock.
			}
			t.Run(action+"/"+scenario, func(t *testing.T) {
				directory := t.TempDir()
				envFile := filepath.Join(directory, ".env")
				if err := config.GenerateEnv(envFile); err != nil {
					t.Fatal(err)
				}
				configuration, err := os.ReadFile(envFile)
				if err != nil {
					t.Fatal(err)
				}
				configuration = bytes.ReplaceAll(configuration, []byte("/var/lib/piped"), []byte(directory))
				if err := os.WriteFile(envFile, configuration, 0600); err != nil {
					t.Fatal(err)
				}
				clear(configuration)
				settings, err := config.LoadConfiguration(envFile)
				if err != nil {
					t.Fatal(err)
				}
				root, err := openUpgradeRoot(settings, true)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				rootDirectory := filepath.Join(settings.DataDirectory, upgradeDirectory)
				const original = "damaged encrypted state fixture"
				if err := root.WriteFile("current", []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
				switch scenario {
				case "configuration":
					if err := os.Chmod(envFile, 0644); err != nil {
						t.Fatal(err)
					}
				case "private directory":
					if err := os.Chmod(rootDirectory, 0755); err != nil {
						t.Fatal(err)
					}
				case "lock":
					release, err := lockUpgrade(root)
					if err != nil {
						t.Fatal(err)
					}
					defer release()
				case "staging cleanup":
					// A nonempty directory cannot be mistaken for a temporary
					// encrypted state file and silently discarded.
					name := ".state-" + strings.Repeat("a", 64)
					if err := root.Mkdir(name, 0700); err != nil {
						t.Fatal(err)
					}
					if err := root.WriteFile(name+"/operator-note", []byte("preserve me"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				ctx := context.Background()
				switch action {
				case "prepare":
					err = PrepareUpgrade(ctx, envFile, "v1.0.0", "v1.0.1", strings.Repeat("a", 64))
				case "rollback":
					err = RollbackUpgrade(ctx, envFile)
				case "rollback intent":
					err = BeginUpgradeRollback(ctx, envFile)
				case "commit":
					err = CommitUpgrade(ctx, envFile, "v1.0.1")
				case "probe":
					var probe string
					probe, err = UpgradeProbe(envFile)
					if probe != "" {
						t.Fatal("failed private state inspection exposed a readiness capability")
					}
				case "startup":
					var startup context.Context
					var gate *UpgradeGate
					startup, gate, err = UpgradeStartup(ctx, envFile, "v1.0.1")
					if startup != nil || gate != nil {
						t.Fatal("unsafe recovery state admitted startup")
					}
				}
				if err == nil {
					t.Fatal("unsafe or busy installation was acknowledged", action, scenario)
				}
				actual, readErr := root.ReadFile("current")
				if readErr != nil || string(actual) != original {
					t.Fatal("refused management changed its retained recovery decision", readErr)
				}
				if _, err := os.Stat(settings.DatabasePath); !os.IsNotExist(err) {
					t.Fatal("failed recovery initialized a database", err)
				}
			})
		}
	}
}

func TestUpgradeManagementPreservesInstallationsWithoutCheckpointState(t *testing.T) {
	envFile, _ := installation(t)
	settings, err := config.LoadConfiguration(envFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"missing directory", "missing state"} {
		t.Run(scenario, func(t *testing.T) {
			if scenario == "missing state" {
				root, err := openUpgradeRoot(settings, true)
				if err != nil {
					t.Fatal(err)
				}
				root.Close()
			}
			ctx := context.Background()
			for _, action := range []func(context.Context, string) error{RollbackUpgrade, BeginUpgradeRollback, func(ctx context.Context, name string) error { return CommitUpgrade(ctx, name, "v1.0.0") }} {
				if err := action(ctx, envFile); err != nil {
					t.Fatal("legacy journal recovery changed an installation without checkpoint authority", err)
				}
			}
			startup, gate, err := UpgradeStartup(ctx, envFile, "v1.0.0")
			if err != nil || startup != ctx || !gate.AllowRequest("POST", "/api/hosts", "") {
				t.Fatal("missing checkpoint state blocked ordinary startup", err)
			}
		})
	}
}

func TestUpgradeRollbackRequiresCandidateSchemaAndResumesTheCompletedSource(t *testing.T) {
	envFile, settings, document, root, state, ctx := preparedUpgrade(t)
	original := state
	state.TargetSchema = strings.Repeat("a", 64)
	if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
		t.Fatal(err)
	}
	if err := RollbackUpgrade(ctx, envFile); err == nil || !strings.Contains(err.Error(), "verified candidate") {
		t.Fatal("restore used code that did not know the upgraded schema", err)
	}
	if err := writeUpgradeState(root, "current", settings, document, original); err != nil {
		t.Fatal(err)
	}
	if err := RollbackUpgrade(ctx, envFile); err != nil {
		t.Fatal(err)
	}
	if err := CommitUpgrade(ctx, envFile, original.Source); err != nil {
		t.Fatal(err)
	}
	startup, gate, err := UpgradeStartup(context.Background(), envFile, original.Source)
	if err != nil || startup == nil || !gate.AllowRequest("POST", "/api/jobs", "") {
		t.Fatal("completed source rollback could not restart normally", err)
	}
}
