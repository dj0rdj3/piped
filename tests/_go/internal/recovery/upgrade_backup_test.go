package recovery

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"piped/internal/capacity"
	"piped/internal/config"
	"piped/internal/secrets"
	"piped/internal/store"
)

func TestUpgradeBackupCapturesCompleteEncryptedInstallationBeforeMigration(t *testing.T) {
	envFile, _ := installation(t)
	settings, document, err := config.LoadConfigurationDocument(envFile)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(document)
	schema, err := store.SchemaFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := PrepareUpgrade(ctx, envFile, "v1.0.0-beta7", "v1.0.0", schema); err != nil {
		t.Fatal(err)
	}
	root, err := openUpgradeRoot(settings, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	state, err := readUpgradeState(root, "current", settings, document)
	if err != nil || state.Phase != "ready" || state.ArchiveSHA256 == "" || state.SourceSchema != schema {
		t.Fatal("checkpoint was acknowledged without durable verified state", err)
	}
	if hash, err := verifyUpgradeBackup(ctx, root, state); err != nil || hash != state.ArchiveSHA256 {
		t.Fatal("checkpoint readback did not match its authenticated archive", err)
	}
	archive, err := root.Open(state.ID + ".piped-backup")
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	stage := t.TempDir()
	if err := decryptArchive(ctx, archive, stage, []byte(state.Passphrase)); err != nil {
		t.Fatal(err)
	}
	for path, expected := range map[string]string{"plugins/example.piped-plugin": "approved archive bytes", "plugin-data/config-one/state": "private plugin data", "official/.piped-plugins-v1.0.0-beta5.json": "official snapshot bytes"} {
		data, err := os.ReadFile(filepath.Join(stage, path))
		if err != nil || string(data) != expected {
			t.Fatal("upgrade backup lost managed files", path, err)
		}
	}
	archivedConfiguration, err := os.ReadFile(filepath.Join(stage, "configuration.env"))
	if err != nil || !bytes.Equal(archivedConfiguration, document) {
		t.Fatal("upgrade backup lost effective configuration", err)
	}
	clear(archivedConfiguration)
	if db, err := store.OpenDatabase(ctx, store.Config{Driver: settings.DatabaseDriver, Path: settings.DatabasePath, DSN: settings.DatabaseDSN}); db != nil || !errors.Is(err, store.ErrUpdateInProgress) {
		if db != nil {
			db.Close()
		}
		t.Fatal("verified checkpoint allowed an unrelated process to migrate or write", err)
	}
	if err := PrepareUpgrade(ctx, envFile, "v1.0.0-beta7", "v1.1.0", schema); err == nil || !strings.Contains(err.Error(), "earlier update") {
		t.Fatal("another update replaced an active recovery checkpoint", err)
	}
	authorized, err := store.WithUpdateAuthority(ctx, state.Authority)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReleaseUpdateGuard(authorized, store.Config{Driver: settings.DatabaseDriver, Path: settings.DatabasePath, DSN: settings.DatabaseDSN}); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeBackupRefusesRecursiveFileRootsAndParallelManagers(t *testing.T) {
	settings, _, root, _ := upgradeStateFixture(t)
	for _, directory := range []string{settings.DataDirectory, filepath.Dir(settings.DataDirectory), filepath.Join(settings.DataDirectory, upgradeDirectory)} {
		settings.PluginDirectory = directory
		if err := ValidateInstallationPaths(settings, ""); err == nil {
			t.Fatal("backup could include its own output", directory)
		}
	}
	settings.PluginDirectory = filepath.Join(settings.DataDirectory, "plugins")
	settings.PluginDataDirectory = filepath.Join(settings.DataDirectory, "plugin-data")
	if err := ValidateInstallationPaths(settings, ""); err != nil {
		t.Fatal("ordinary installation paths rejected", err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(settings.DataDirectory, alias); err != nil {
		t.Fatal(err)
	}
	settings.PluginDirectory = alias
	if err := ValidateInstallationPaths(settings, ""); err == nil {
		t.Fatal("symlink alias concealed a recursive backup root")
	}
	settings.PluginDirectory = filepath.Join(alias, "outside-state")
	settings.DatabaseDriver, settings.DatabasePath = "sqlite", filepath.Join(settings.DataDirectory, "outside-state", "database.db")
	if err := ValidateInstallationPaths(settings, ""); err == nil {
		t.Fatal("absent paths beneath an alias concealed a database in plugin storage")
	}
	settings.DatabaseDriver = "postgres"
	if err := ValidateInstallationPaths(settings, filepath.Join(settings.DataDirectory, "outside-state", ".env")); err == nil {
		t.Fatal("plugin recovery could overwrite the active configuration")
	}
	release, err := lockUpgrade(root)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := lockUpgrade(root); err == nil || other != nil {
		if other != nil {
			other()
		}
		t.Fatal("two processes could manage the same checkpoint")
	}
	release()
	release, err = lockUpgrade(root)
	if err != nil {
		t.Fatal("checkpoint lock survived normal process completion", err)
	}
	release()
}

func TestUpgradePathValidationPropagatesInvalidPathsWithoutCreatingStorage(t *testing.T) {
	settings, _, _, _ := upgradeStateFixture(t)
	settings.PluginDirectory = "\x00invalid-plugin-root"
	if err := ValidateInstallationPaths(settings, ""); err == nil {
		t.Fatal("checkpoint accepted an invalid plugin root")
	}
	settings.PluginDirectory = filepath.Join(settings.DataDirectory, "plugins")
	settings.DataDirectory = "\x00invalid-checkpoint-root"
	if err := ValidateInstallationPaths(settings, ""); err == nil {
		t.Fatal("checkpoint accepted an invalid protected recovery path")
	}
}

func TestUpgradePreparationRefusesRecursiveConfigurationBeforePublishingState(t *testing.T) {
	envFile, _ := installation(t)
	settings, err := config.LoadConfiguration(envFile)
	if err != nil {
		t.Fatal(err)
	}
	document, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(document)
	before := "PIPED_PLUGIN_DIRECTORY=" + settings.PluginDirectory + "\n"
	if bytes.Count(document, []byte(before)) != 1 {
		t.Fatal("recursive path fixture did not identify one plugin setting")
	}
	document = bytes.Replace(document, []byte(before), []byte("PIPED_PLUGIN_DIRECTORY="+settings.DataDirectory+"\n"), 1)
	if err := os.WriteFile(envFile, document, 0600); err != nil {
		t.Fatal(err)
	}
	schema, err := store.SchemaFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareUpgrade(context.Background(), envFile, "v1.0.0-beta7", "v1.0.0", schema); err == nil || !strings.Contains(err.Error(), "cannot contain") {
		t.Fatal("recursive automatic backup was admitted", err)
	}
	if _, err := os.Stat(filepath.Join(settings.DataDirectory, upgradeDirectory)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recursive backup published private recovery state", err)
	}
}

func TestUpgradeBackupDetectsDamageAndPrunesOnlyOwnedObsoleteArchives(t *testing.T) {
	settings, document, root, current := upgradeStateFixture(t)
	previous := current
	previous.ID = upgradeRandom()
	previous.Phase, previous.ArchiveSHA256 = "committed", strings.Repeat("a", 64)
	if err := writeUpgradeState(root, "previous", settings, document, previous); err != nil {
		t.Fatal(err)
	}
	obsolete := upgradeRandom() + ".piped-backup"
	for _, name := range []string{current.ID + ".piped-backup", previous.ID + ".piped-backup", obsolete, "operator-backup.piped-backup", "notes"} {
		if err := os.WriteFile(filepath.Join(settings.DataDirectory, upgradeDirectory, name), []byte("damaged or unrelated fixture data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := verifyUpgradeBackup(context.Background(), root, current); !errors.Is(err, ErrArchive) {
		t.Fatal("corrupt checkpoint was verified", err)
	}
	if err := pruneUpgradeBackups(root, settings, document, current); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Lstat(obsolete); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("obsolete owned checkpoint was retained", err)
	}
	for _, name := range []string{current.ID + ".piped-backup", previous.ID + ".piped-backup", "operator-backup.piped-backup", "notes"} {
		if _, err := root.Lstat(name); err != nil {
			t.Fatal("cleanup removed a retained or unrelated file", name, err)
		}
	}
}

func TestUpgradeCleanupRemovesKilledOperationSpoolsWithoutFollowingLinks(t *testing.T) {
	settings, _, root, state := upgradeStateFixture(t)
	directory := filepath.Join(settings.DataDirectory, upgradeDirectory)
	removed := []string{}
	for _, prefix := range []string{".backup-stage-", ".restore-stage-"} {
		stage, err := os.MkdirTemp(directory, prefix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stage, "private-spool"), []byte("synthetic plaintext staging data"), 0600); err != nil {
			t.Fatal(err)
		}
		removed = append(removed, filepath.Base(stage))
	}
	temporary := ".state-" + strings.Repeat("a", 64)
	if err := os.WriteFile(filepath.Join(directory, temporary), []byte("encrypted incomplete state"), 0600); err != nil {
		t.Fatal(err)
	}
	removed = append(removed, temporary)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("unrelated bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink(outside, ".restore-stage-123"); err != nil {
		t.Fatal(err)
	}
	removed = append(removed, ".restore-stage-123")
	preserved := []string{state.ID + ".piped-backup", "current", "previous", "operation.lock", ".backup-stage-operator", ".restore-stage--1", ".backup-stage-12345678901", ".state-not-a-managed-nonce"}
	for _, name := range preserved {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("retained bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := cleanupUpgradeStages(root); err != nil {
		t.Fatal(err)
	}
	for _, name := range removed {
		if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("killed operation's disposable spool was retained", name, err)
		}
	}
	for _, name := range preserved {
		if _, err := root.Lstat(name); err != nil {
			t.Fatal("cleanup removed a recovery artifact or unrelated file", name, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(outside, "keep")); err != nil || string(data) != "unrelated bytes" {
		t.Fatal("cleanup followed a staging symlink", err)
	}
	if err := cleanupUpgradeStages(root); err != nil {
		t.Fatal("empty cleanup was not idempotent", err)
	}
}

func TestConsecutiveUpgradeBackupsRetainTwoVerifiedArchivesAndFinishPriorCommit(t *testing.T) {
	envFile, settings, document, root, original, ctx := preparedUpgrade(t)
	// Model interruption after the commit decision, before SQL guard cleanup.
	original.Phase = "committed"
	if err := writeUpgradeState(root, "current", settings, document, original); err != nil {
		t.Fatal(err)
	}
	for index, transition := range []struct{ source, target string }{{"v1.0.0", "v1.1.0"}, {"v1.1.0", "v1.2.0"}} {
		if err := PrepareUpgrade(ctx, envFile, transition.source, transition.target, original.TargetSchema); err != nil {
			t.Fatal("consecutive checkpoint could not finish and replace its predecessor", err)
		}
		current, err := readUpgradeState(root, "current", settings, document)
		if err != nil || current.Phase != "ready" || current.Source != transition.source || current.ID == original.ID {
			t.Fatal("new checkpoint reused its predecessor's identity or was incomplete", err)
		}
		previous, err := readUpgradeState(root, "previous", settings, document)
		if err != nil || previous.Target != transition.source || previous.ArchiveSHA256 == "" {
			t.Fatal("last verified checkpoint was not retained", err)
		}
		for _, state := range []upgradeState{current, previous} {
			if _, err := verifyUpgradeBackup(context.Background(), root, state); err != nil {
				t.Fatal("retained checkpoint could not be authenticated", err)
			}
		}
		if err := CommitUpgrade(ctx, envFile, transition.target); err != nil {
			t.Fatal(err)
		}
		if index == 1 {
			if _, err := root.Lstat(original.ID + ".piped-backup"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("third checkpoint retained obsolete disk usage", err)
			}
		}
	}
	entries, err := os.ReadDir(filepath.Join(settings.DataDirectory, upgradeDirectory))
	if err != nil {
		t.Fatal(err)
	}
	archives := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".piped-backup") {
			archives++
		}
	}
	if archives != 2 {
		t.Fatal("checkpoint retention is not bounded to current and previous", archives)
	}
}

type upgradeCapacityProbe func() capacity.State

func (probe upgradeCapacityProbe) State() capacity.State { return probe() }

func TestUpgradePreparationPressureNeverPublishesAnIncompleteCheckpoint(t *testing.T) {
	for _, phase := range []string{"database spool", "encrypted archive"} {
		t.Run(phase, func(t *testing.T) {
			envFile, _ := installation(t)
			settings, err := config.LoadConfiguration(envFile)
			if err != nil {
				t.Fatal(err)
			}
			db, err := store.OpenDatabase(context.Background(), upgradeStoreConfig(settings))
			if err != nil {
				t.Fatal(err)
			}
			original, err := db.UserByName(context.Background(), "admin")
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			schema, err := store.SchemaFingerprint()
			if err != nil {
				t.Fatal(err)
			}
			var reached atomic.Bool
			probe := upgradeCapacityProbe(func() capacity.State {
				limited := phase == "database spool"
				if !limited {
					entries, err := os.ReadDir(filepath.Join(settings.DataDirectory, upgradeDirectory))
					if err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Error("capacity fixture could not inspect its own archive directory", err)
					}
					for _, entry := range entries {
						limited = limited || strings.HasSuffix(entry.Name(), ".piped-backup")
					}
				}
				if limited {
					reached.Store(true)
					return capacity.State{Known: true, Limited: true, MinimumMiB: 1048576}
				}
				return capacity.State{Known: true, MinimumMiB: 256}
			})
			ctx := capacity.WithMonitor(context.Background(), probe)
			if err := PrepareUpgrade(ctx, envFile, "v1.0.0-beta7", "v1.0.0", schema); !errors.Is(err, capacity.ErrLimited) || !reached.Load() {
				t.Fatal("storage pressure was missed or an incomplete checkpoint was acknowledged", reached.Load(), err)
			}
			status, err := InspectUpgrade(envFile)
			if err != nil || status.Phase != "creating" {
				t.Fatal("incomplete checkpoint was published as ready or lost recovery authority", status.Phase, err)
			}
			if err := RollbackUpgrade(context.Background(), envFile); err != nil {
				t.Fatal("interrupted preparation cleanup failed", err)
			}
			db, err = store.OpenDatabase(context.Background(), upgradeStoreConfig(settings))
			if err != nil {
				t.Fatal("failed preparation left the source fenced after cleanup", err)
			}
			actual, readErr := db.UserByName(context.Background(), "admin")
			closeErr := db.Close()
			if readErr != nil || closeErr != nil || actual.ID != original.ID || actual.PasswordHash != original.PasswordHash {
				t.Fatal("failed preparation changed original administrator credentials", readErr, closeErr)
			}
			if err := PrepareUpgrade(context.Background(), envFile, "v1.0.0-beta7", "v1.0.0", schema); err != nil {
				t.Fatal("healthy storage could not retry preparation", err)
			}
			if err := CommitUpgrade(context.Background(), envFile, "v1.0.0"); err != nil {
				t.Fatal("retried checkpoint could not commit", err)
			}
		})
	}
}

func TestUpgradeArchiveReadbackRefusesMissingUnsafeOrReboundFiles(t *testing.T) {
	for _, scenario := range []string{"missing", "directory", "public", "oversized", "wrong digest", "wrong passphrase"} {
		t.Run(scenario, func(t *testing.T) {
			settings, document, root, state := upgradeStateFixture(t)
			name := state.ID + ".piped-backup"
			if scenario == "directory" {
				if err := root.Mkdir(name, 0700); err != nil {
					t.Fatal(err)
				}
			} else if scenario != "missing" {
				payload := []byte("synthetic archive member")
				version := store.DatabaseVersion{Format: 2, Driver: "sqlite", Schema: state.SourceSchema}
				if err := sealUpgradeBackup(context.Background(), root, settings, document, state, version, bytes.NewReader(payload), int64(len(payload))); err != nil {
					t.Fatal(err)
				}
				digest, err := verifyUpgradeBackup(context.Background(), root, state)
				if err != nil || len(digest) != 64 {
					t.Fatal("readback fixture is not an authenticated archive", err)
				}
				switch scenario {
				case "public":
					if err := root.Chmod(name, 0644); err != nil {
						t.Fatal(err)
					}
				case "oversized":
					file, err := root.OpenFile(name, os.O_RDWR, 0)
					if err != nil {
						t.Fatal(err)
					}
					// A sparse length checks the boundary without allocating data.
					truncateErr := file.Truncate(2*(1<<40) + 1)
					closeErr := file.Close()
					if truncateErr != nil || closeErr != nil {
						t.Fatal(truncateErr, closeErr)
					}
				case "wrong digest":
					state.ArchiveSHA256 = strings.Repeat("f", 64)
					if digest == state.ArchiveSHA256 {
						t.Fatal("digest conflict fixture did not change the expected hash")
					}
				case "wrong passphrase":
					state.Passphrase = upgradeRandom()
				}
			}
			if _, err := verifyUpgradeBackup(context.Background(), root, state); err == nil {
				t.Fatal("missing, unsafe or rebound archive passed authenticated readback")
			}
		})
	}
}

func TestUpgradePreparationWithWrongKeyDoesNotBlockTheCorrectInstallation(t *testing.T) {
	envFile, _ := installation(t)
	schema, err := store.SchemaFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{73}, 32)))
	if err := PrepareUpgrade(context.Background(), envFile, "v1.0.0-beta7", "v1.0.0", schema); !errors.Is(err, secrets.ErrDecrypt) {
		t.Fatal("mismatched deployment key was not refused before checkpoint creation", err)
	}
	if err := os.Unsetenv("PIPED_ENCRYPTION_KEY"); err != nil {
		t.Fatal(err)
	}
	if _, gate, err := UpgradeStartup(context.Background(), envFile, "v1.0.0-beta7"); err != nil || gate == nil || !gate.AllowRequest("POST", "/api/hosts", "") {
		t.Fatal("a rejected key left recovery state that blocked the unchanged correct installation", err)
	}
	if err := PrepareUpgrade(context.Background(), envFile, "v1.0.0-beta7", "v1.0.0", schema); err != nil {
		t.Fatal("correct deployment key could not retry after a refused preparation", err)
	}
	if err := RollbackUpgrade(context.Background(), envFile); err != nil {
		t.Fatal(err)
	}
	if err := CommitUpgrade(context.Background(), envFile, "v1.0.0-beta7"); err != nil {
		t.Fatal(err)
	}
}
