package recovery

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"piped/internal/config"
	"piped/internal/store"
)

func TestUpgradePreparationCannotCollectManagedPluginFilesAsAbandonedStages(t *testing.T) {
	envFile, _ := installation(t)
	settings, err := config.LoadConfiguration(envFile)
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(settings.DataDirectory, ".piped-upgrade", ".backup-stage-123")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(directory, "custom.piped-plugin")
	const contents = "operator-managed package must survive rejected configuration"
	if err := os.WriteFile(filename, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_PLUGIN_DIRECTORY", directory)
	schema, err := store.SchemaFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	prepareErr := PrepareUpgrade(context.Background(), envFile, "v1.0.0-beta7", "v1.0.0", schema)
	data, readErr := os.ReadFile(filename)
	if prepareErr == nil || readErr != nil || string(data) != contents {
		t.Fatalf("checkpoint preparation must reject reserved input paths without collecting managed files: prepare=%v read=%v preserved=%v", prepareErr, readErr, string(data) == contents)
	}
}

func TestPluginReconciliationCannotIncludeTheRunningApplication(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	settings := &config.Configuration{DataDirectory: base, DatabaseDriver: "sqlite", DatabasePath: filepath.Join(base, "piped.db"), PluginDirectory: filepath.Dir(executable)}
	if err := ValidateInstallationPaths(settings, filepath.Join(base, ".env")); err == nil {
		t.Fatal("plugin reconciliation could overwrite the running executable and updater journals")
	}
	settings.PluginDirectory = filepath.Join(base, "plugins")
	settings.PluginDataDirectory = filepath.Dir(executable)
	if err := ValidateInstallationPaths(settings, filepath.Join(base, ".env")); err == nil {
		t.Fatal("plugin data reconciliation could overwrite the application")
	}
}

func TestRunningApplicationCannotLiveInsideThePrivateCheckpoint(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	directory := filepath.Join(base, ".piped-upgrade", ".backup-stage-123")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(directory, "recovery.test")
	if err := os.WriteFile(copied, contents, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, copied, "-test.run=^TestCheckpointExecutableLocationHelper$", "-test.v")
	command.Env = append(os.Environ(), "PIPED_UPGRADE_EXECUTABLE_FIXTURE="+base)
	output, err := command.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("--- PASS: TestCheckpointExecutableLocationHelper")) {
		t.Fatalf("reserved executable location was not rejected: %v\n%s", err, output)
	}
}

func TestCheckpointExecutableLocationHelper(t *testing.T) {
	base := os.Getenv("PIPED_UPGRADE_EXECUTABLE_FIXTURE")
	if base == "" {
		return
	}
	settings := &config.Configuration{DataDirectory: base, DatabaseDriver: "sqlite", DatabasePath: filepath.Join(base, "piped.db"), PluginDirectory: filepath.Join(base, "plugins")}
	if err := ValidateInstallationPaths(settings, filepath.Join(base, ".env")); err == nil {
		t.Fatal("update cleanup could delete its own retained executables")
	}
}

func TestUpgradePathsKeepEveryManagedInputOutsideThePrivateCheckpoint(t *testing.T) {
	base := t.TempDir()
	checkpoint := filepath.Join(base, ".piped-upgrade")
	if err := os.Mkdir(checkpoint, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "checkpoint-alias")
	if err := os.Symlink(checkpoint, alias); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"packages", "plugin data", "database", "configuration", "CA", "alias", "invalid database", "invalid configuration", "invalid CA", "distinct prefix"} {
		t.Run(scenario, func(t *testing.T) {
			settings := &config.Configuration{DataDirectory: base, DatabaseDriver: "sqlite", DatabasePath: filepath.Join(base, "piped.db"), PluginDirectory: filepath.Join(base, "plugins"), PluginDataDirectory: filepath.Join(base, "plugin-data")}
			envFile := filepath.Join(base, ".env")
			switch scenario {
			case "packages":
				settings.PluginDirectory = filepath.Join(checkpoint, ".backup-stage-123")
			case "plugin data":
				settings.PluginDataDirectory = filepath.Join(checkpoint, ".restore-stage-456")
			case "database":
				settings.DatabasePath = filepath.Join(checkpoint, ".backup-stage-123", "piped.db")
			case "configuration":
				envFile = filepath.Join(checkpoint, ".restore-stage-456", ".env")
			case "CA":
				settings.PluginCAFile = filepath.Join(checkpoint, ".backup-stage-123", "ca.pem")
			case "alias":
				settings.PluginDataDirectory = filepath.Join(alias, "not-created-yet")
			case "invalid database":
				settings.DatabasePath = "\x00"
			case "invalid configuration":
				envFile = "\x00"
			case "invalid CA":
				settings.PluginCAFile = "\x00"
			case "distinct prefix":
				settings.PluginDirectory = filepath.Join(base, ".piped-upgrade-operator", "plugins")
				settings.PluginCAFile = filepath.Join(settings.PluginDirectory, "ca.pem")
			}
			err := ValidateInstallationPaths(settings, envFile)
			if (err == nil) != (scenario == "distinct prefix") {
				t.Fatal("managed input crossed the checkpoint namespace, or an independent path was rejected", err)
			}
		})
	}
}

func TestManagedInputsAndRestoreNamesCannotCollideWithUpdaterControlFiles(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{".piped-upgrade", ".piped-update.sock", ".piped-update.lock", ".piped-update-progress.json", ".piped-update-temporary", ".piped-plugins-v1.0.1.json", ".piped-plugins-v1.0.1.json.next"} {
		if validConfigurationName(name) {
			t.Fatal("restore accepted an updater-owned configuration name", name)
		}
		for _, input := range []string{"configuration", "database", "CA", "packages", "plugin data"} {
			t.Run(name+"/"+input, func(t *testing.T) {
				settings := &config.Configuration{DataDirectory: base, DatabaseDriver: "sqlite", DatabasePath: filepath.Join(base, "piped.db"), PluginDirectory: filepath.Join(base, "plugins"), PluginDataDirectory: filepath.Join(base, "plugin-data")}
				envFile := filepath.Join(base, ".env")
				path := filepath.Join(base, name)
				switch input {
				case "configuration":
					envFile = path
				case "database":
					settings.DatabasePath = path
				case "CA":
					settings.PluginCAFile = path
				case "packages":
					settings.PluginDirectory = filepath.Join(path, "packages")
				case "plugin data":
					settings.PluginDataDirectory = filepath.Join(path, "state")
				}
				if err := ValidateInstallationPaths(settings, envFile); err == nil {
					t.Fatal("managed input collided with updater state", input, name)
				}
			})
		}
	}
	outside := t.TempDir()
	settings := &config.Configuration{DataDirectory: base, DatabaseDriver: "sqlite", DatabasePath: filepath.Join(base, "piped.db"), PluginDirectory: filepath.Join(outside, ".piped-upgrade"), PluginCAFile: filepath.Join(outside, ".piped-plugins-v1.0.1.json")}
	if err := ValidateInstallationPaths(settings, filepath.Join(outside, ".piped-update-progress.json")); err != nil {
		t.Fatal("independent paths outside the managed data directory were rejected", err)
	}
}

func TestCheckpointAliasCannotMoveTheReservedDataNamespace(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(base, ".piped-upgrade")); err != nil {
		t.Fatal(err)
	}
	settings := &config.Configuration{DataDirectory: base, DatabaseDriver: "sqlite", DatabasePath: filepath.Join(base, "piped.db"), PluginDirectory: filepath.Join(base, "plugins")}
	if err := ValidateInstallationPaths(settings, filepath.Join(base, ".env")); err != nil {
		t.Fatal("independent managed inputs were rejected", err)
	}
	if err := ValidateInstallationPaths(settings, filepath.Join(base, ".piped-update-progress.json")); err == nil {
		t.Fatal("checkpoint alias moved the reserved namespace away from the data directory")
	}
	settings.PluginDirectory = filepath.Join(outside, ".backup-stage-123")
	if err := ValidateInstallationPaths(settings, filepath.Join(base, ".env")); err == nil {
		t.Fatal("checkpoint alias concealed managed inputs inside private recovery state")
	}
}

func TestUnresolvableCheckpointCannotValidateInstallationPaths(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, ".piped-upgrade")
	if err := os.Symlink(path, path); err != nil {
		t.Fatal(err)
	}
	settings := &config.Configuration{DataDirectory: base}
	if err := ValidateInstallationPaths(settings, filepath.Join(base, ".env")); err == nil {
		t.Fatal("unresolvable private checkpoint was accepted")
	}
}

func TestNativeUpdateSiblingsCannotBeManagedInstallationInputs(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	for _, suffix := range []string{".previous", ".next", ".update-pending", ".update-handoff"} {
		for _, input := range []string{"configuration", "database", "CA", "packages", "plugin data"} {
			t.Run(suffix+"/"+input, func(t *testing.T) {
				settings := &config.Configuration{DataDirectory: base, DatabaseDriver: "sqlite", DatabasePath: filepath.Join(base, "piped.db")}
				envFile := filepath.Join(base, ".env")
				path := executable + suffix
				switch input {
				case "configuration":
					envFile = path
				case "database":
					settings.DatabasePath = path
				case "CA":
					settings.PluginCAFile = path
				case "packages":
					settings.PluginDirectory = filepath.Join(path, "packages")
				case "plugin data":
					settings.PluginDataDirectory = filepath.Join(path, "state")
				}
				if err := ValidateInstallationPaths(settings, envFile); err == nil {
					t.Fatal("managed input collided with a native update sibling", input, suffix)
				}
			})
		}
	}
}

func TestUpdaterOwnedAliasesCannotConcealManagedFiles(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	filename := filepath.Join(outside, "ca.pem")
	const contents = "operator-owned certificate must remain intact"
	if err := os.WriteFile(filename, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filename, filepath.Join(base, ".piped-plugins-v1.0.1.json.next")); err != nil {
		t.Fatal(err)
	}
	settings := &config.Configuration{DataDirectory: base, PluginCAFile: filename}
	if err := ValidateInstallationPaths(settings, filepath.Join(outside, ".env")); err == nil {
		t.Fatal("private updater alias concealed an operator-managed certificate")
	}
	data, err := os.ReadFile(filename)
	if err != nil || string(data) != contents {
		t.Fatal("path inspection changed the operator's file", err)
	}
}

func TestInstallationPathInspectionHandlesAbsentAndInvalidStateRoots(t *testing.T) {
	base := t.TempDir()
	settings := &config.Configuration{DataDirectory: filepath.Join(base, "absent")}
	if err := ValidateInstallationPaths(settings, filepath.Join(base, ".env")); err != nil {
		t.Fatal("an uninitialized data directory was rejected", err)
	}
	if _, err := os.Stat(settings.DataDirectory); !os.IsNotExist(err) {
		t.Fatal("path validation created the data directory", err)
	}
	filename := filepath.Join(base, "regular-file")
	if err := os.WriteFile(filename, nil, 0600); err != nil {
		t.Fatal(err)
	}
	settings.DataDirectory = filename
	if err := ValidateInstallationPaths(settings, filepath.Join(base, ".env")); err == nil {
		t.Fatal("non-directory state root was accepted")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := executable + ".next"
	if err := os.Symlink(path, path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
	})
	settings.DataDirectory = base
	if err := ValidateInstallationPaths(settings, filepath.Join(base, ".env")); err == nil {
		t.Fatal("unresolvable native updater sibling was accepted")
	}
}

func TestUpgradeManagementValidatesChangedPathsBeforeCleaningAnything(t *testing.T) {
	for _, operation := range []string{"preflight", "prepare with reserve disabled", "begin rollback", "rollback", "commit"} {
		t.Run(operation, func(t *testing.T) {
			envFile, _ := installation(t)
			settings, err := config.LoadConfiguration(envFile)
			if err != nil {
				t.Fatal(err)
			}
			directory := filepath.Join(settings.DataDirectory, ".piped-upgrade", ".restore-stage-456")
			if err := os.MkdirAll(directory, 0700); err != nil {
				t.Fatal(err)
			}
			filename := filepath.Join(directory, "plugin-state")
			const contents = "existing plugin state must remain byte-for-byte intact"
			if err := os.WriteFile(filename, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PIPED_PLUGIN_DATA_DIRECTORY", directory)
			ctx := context.Background()
			switch operation {
			case "preflight":
				err = PreflightUpgradeSpace(ctx, envFile)
			case "prepare with reserve disabled":
				t.Setenv("PIPED_MIN_FREE_DISK_MIB", "0")
				err = PrepareUpgrade(ctx, envFile, "v1.0.0-beta7", "v1.0.0", "unused-before-path-validation")
			case "begin rollback":
				err = BeginUpgradeRollback(ctx, envFile)
			case "rollback":
				err = RollbackUpgrade(ctx, envFile)
			case "commit":
				err = CommitUpgrade(ctx, envFile, "v1.0.0")
			}
			data, readErr := os.ReadFile(filename)
			if err == nil || readErr != nil || string(data) != contents {
				t.Fatalf("invalid path reached cleanup: operation=%s error=%v read=%v preserved=%v", operation, err, readErr, string(data) == contents)
			}
		})
	}
}
