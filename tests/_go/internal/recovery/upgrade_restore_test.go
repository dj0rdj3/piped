package recovery

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/auth"
	"piped/internal/config"
	"piped/internal/store"
)

func TestUpgradeRollbackRestoresConfiguredCertificateRoots(t *testing.T) {
	envFile, _ := installation(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	server.Close()
	ca := filepath.Join(t.TempDir(), "homelab-ca.pem")
	if err := os.WriteFile(ca, certificate, 0644); err != nil {
		t.Fatal(err)
	}
	document, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(document)
	if bytes.Count(document, []byte("PIPED_PLUGIN_CA_FILE=\n")) != 1 {
		t.Fatal("CA fixture did not identify exactly one setting")
	}
	document = bytes.Replace(document, []byte("PIPED_PLUGIN_CA_FILE=\n"), []byte("PIPED_PLUGIN_CA_FILE="+ca+"\n"), 1)
	if err := os.WriteFile(envFile, document, 0600); err != nil {
		t.Fatal(err)
	}
	schema, err := store.SchemaFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := PrepareUpgrade(ctx, envFile, "v1.0.0-beta7", "v1.0.0", schema); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ca, []byte("candidate trust material"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := RollbackUpgrade(ctx, envFile); err != nil {
		t.Fatal(err)
	}
	restored, err := config.ReadPluginCAFile(ca)
	if err != nil || !bytes.Equal(restored, certificate) {
		t.Fatal("rollback lost the original operator trust roots", err)
	}
	status, err := InspectUpgrade(envFile)
	if err != nil || status.Phase != "restored" {
		t.Fatal("CA restoration was not included in the durable recovery decision", status, err)
	}
	if err := CommitUpgrade(ctx, envFile, "v1.0.0-beta7"); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeSingleFileRestoreRejectsMissingInputsAndLinksWithoutChangingTargets(t *testing.T) {
	for _, scenario := range []string{"missing source root", "missing destination root", "missing source file", "destination link"} {
		t.Run(scenario, func(t *testing.T) {
			stage, target := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(stage, "trusted-ca.pem"), []byte("original CA bytes"), 0600); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(outside, []byte("outside bytes"), 0600); err != nil {
				t.Fatal(err)
			}
			destination := filepath.Join(target, "ca.pem")
			switch scenario {
			case "missing source root":
				stage = filepath.Join(stage, "missing")
			case "missing destination root":
				destination = filepath.Join(target, "missing", "ca.pem")
			case "missing source file":
				if err := os.Remove(filepath.Join(stage, "trusted-ca.pem")); err != nil {
					t.Fatal(err)
				}
			case "destination link":
				if err := os.Symlink(outside, destination); err != nil {
					t.Fatal(err)
				}
			}
			if err := restoreUpgradeSingleFile(context.Background(), stage, "trusted-ca.pem", destination); err == nil {
				t.Fatal("unsafe single-file restore was acknowledged")
			}
			data, err := os.ReadFile(outside)
			if err != nil || string(data) != "outside bytes" {
				t.Fatal("single-file recovery changed an unrelated file", err)
			}
		})
	}
}

func preparedUpgrade(t *testing.T) (string, *config.Configuration, []byte, *os.Root, upgradeState, context.Context) {
	t.Helper()
	envFile, _ := installation(t)
	settings, document, err := config.LoadConfigurationDocument(envFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clear(document) })
	schema, err := store.SchemaFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareUpgrade(context.Background(), envFile, "v1.0.0-beta7", "v1.0.0", schema); err != nil {
		t.Fatal(err)
	}
	root, err := openUpgradeRoot(settings, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	state, err := readUpgradeState(root, "current", settings, document)
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := store.WithUpdateAuthority(context.Background(), state.Authority)
	if err != nil {
		t.Fatal(err)
	}
	return envFile, settings, document, root, state, ctx
}

func TestUpgradeRollbackRestoresDatabaseAndFilesBeforeReopeningWrites(t *testing.T) {
	envFile, settings, document, root, _, ctx := preparedUpgrade(t)
	db, err := store.OpenDatabase(ctx, upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal(err)
	}
	service := auth.New(db)
	_, token, err := service.Login(ctx, "admin", "original admin password")
	if err != nil {
		t.Fatal(err)
	}
	actor, err := service.Resolve(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateUser(ctx, actor, "candidate-user", "synthetic candidate hash"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"plugins/example.piped-plugin": "candidate package", "plugin-data/config-one/state": "candidate state", "plugin-data/candidate-only": "new candidate data", ".piped-plugins-candidate.json": "candidate metadata"} {
		if err := os.WriteFile(filepath.Join(settings.DataDirectory, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RollbackUpgrade(ctx, envFile); err != nil {
		t.Fatal(err)
	}
	if err := RollbackUpgrade(ctx, envFile); err != nil {
		t.Fatal("repeated restored checkpoint was not idempotent", err)
	}
	state, err := readUpgradeState(root, "current", settings, document)
	if err != nil || state.Phase != "restored" {
		t.Fatal("rollback was not durably marked before restarting the old version", err)
	}
	for name, expected := range map[string]string{"plugins/example.piped-plugin": "approved archive bytes", "plugin-data/config-one/state": "private plugin data", ".piped-plugins-v1.0.0-beta5.json": "official snapshot bytes"} {
		data, err := os.ReadFile(filepath.Join(settings.DataDirectory, name))
		if err != nil || string(data) != expected {
			t.Fatal("rollback lost an original file", name, err)
		}
	}
	for _, name := range []string{"plugin-data/candidate-only", ".piped-plugins-candidate.json"} {
		if _, err := os.Lstat(filepath.Join(settings.DataDirectory, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("rollback kept candidate-only state", name, err)
		}
	}
	if db, err := store.OpenDatabase(context.Background(), upgradeStoreConfig(settings)); db != nil || !errors.Is(err, store.ErrUpdateInProgress) {
		if db != nil {
			db.Close()
		}
		t.Fatal("rollback opened another writer before the old deployment was ready", err)
	}
	if err := CommitUpgrade(ctx, envFile, "v1.0.0"); err == nil {
		t.Fatal("candidate could commit a rollback intended for the previous version")
	}
	if err := CommitUpgrade(ctx, envFile, "v1.0.0-beta7"); err != nil {
		t.Fatal(err)
	}
	if err := CommitUpgrade(ctx, envFile, "v1.0.0-beta7"); err != nil {
		t.Fatal("repeated rollback commit failed", err)
	}
	db, err = store.OpenDatabase(context.Background(), upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.UserByName(context.Background(), "candidate-user"); err == nil {
		t.Fatal("candidate-only data survived rollback")
	}
	if _, _, err := auth.New(db).Login(context.Background(), "admin", "original admin password"); err != nil {
		t.Fatal("rollback did not preserve the administrator's password", err)
	}
}

func TestCommittedUpgradeNeverRestoresBackupOverAcknowledgedWrites(t *testing.T) {
	envFile, settings, document, root, _, ctx := preparedUpgrade(t)
	if err := CommitUpgrade(ctx, envFile, "v1.0.0-beta7"); err == nil {
		t.Fatal("previous version committed the candidate installation")
	}
	if err := CommitUpgrade(ctx, envFile, "v1.0.0"); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenDatabase(context.Background(), upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := auth.New(db)
	_, token, err := service.Login(context.Background(), "admin", "original admin password")
	if err != nil {
		t.Fatal(err)
	}
	actor, err := service.Resolve(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateUser(context.Background(), actor, "acknowledged-user", "synthetic password hash"); err != nil {
		t.Fatal(err)
	}
	if err := RollbackUpgrade(ctx, envFile); !errors.Is(err, ErrUpgradeCommitted) {
		t.Fatal("committed upgrade could restore stale data", err)
	}
	if _, err := db.UserByName(context.Background(), "acknowledged-user"); err != nil {
		t.Fatal("refused rollback lost an acknowledged mutation", err)
	}
	state, err := readUpgradeState(root, "current", settings, document)
	if err != nil || state.Phase != "committed" {
		t.Fatal("irreversible commit decision was lost", err)
	}
	if err := CommitUpgrade(ctx, envFile, "v1.0.0"); err != nil {
		t.Fatal("commit cleanup could not be retried", err)
	}
}

func TestRollbackDecisionPreventsALateCommitBeforeCandidateShutdown(t *testing.T) {
	envFile, settings, document, root, state, ctx := preparedUpgrade(t)
	if err := BeginUpgradeRollback(ctx, envFile); err != nil {
		t.Fatal(err)
	}
	if err := BeginUpgradeRollback(ctx, envFile); err != nil {
		t.Fatal("repeated rollback intent was not idempotent", err)
	}
	decided, err := readUpgradeState(root, "current", settings, document)
	if err != nil || decided.Phase != "rollback_pending" {
		t.Fatal("rollback direction was not durably decided before stopping the candidate", err)
	}
	if err := CommitUpgrade(ctx, envFile, state.Target); err == nil {
		t.Fatal("late commit reopened candidate writes after rollback admission")
	}
	if _, _, err := UpgradeStartup(context.Background(), envFile, state.Target); err == nil {
		t.Fatal("candidate restarted after a durable rollback decision")
	}
	if err := RollbackUpgrade(ctx, envFile); err != nil {
		t.Fatal(err)
	}
	if err := CommitUpgrade(ctx, envFile, state.Source); err != nil {
		t.Fatal("previous version could not complete the decided rollback", err)
	}
}

func TestUpgradeRecoveryRejectsChangedConfigurationAndDamagedBackup(t *testing.T) {
	for _, scenario := range []string{"configuration", "ciphertext"} {
		t.Run(scenario, func(t *testing.T) {
			envFile, settings, document, root, state, ctx := preparedUpgrade(t)
			if scenario == "configuration" {
				original, err := os.ReadFile(envFile)
				if err != nil {
					t.Fatal(err)
				}
				defer clear(original)
				changed := bytes.Replace(original, []byte("PIPED_LOG_RETENTION_DAYS=30\n"), []byte("PIPED_LOG_RETENTION_DAYS=19\n"), 1)
				defer clear(changed)
				if bytes.Equal(changed, original) {
					t.Fatal("configuration conflict fixture did not change its effective value")
				}
				if err := os.WriteFile(envFile, changed, 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(filepath.Join(settings.DataDirectory, upgradeDirectory, state.ID+".piped-backup"), []byte("corrupt archive"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := RollbackUpgrade(ctx, envFile); err == nil {
				t.Fatal("unsafe restore was accepted", scenario)
			}
			actual, err := readUpgradeState(root, "current", settings, document)
			if err != nil || actual.Phase != "ready" {
				t.Fatal("refused restore changed its durable decision", err)
			}
		})
	}
}

func TestUpgradeFileRestoreKeepsMatchingInodesAndRejectsLinks(t *testing.T) {
	source, target := t.TempDir(), t.TempDir()
	for _, directory := range []string{source, target} {
		if err := os.WriteFile(filepath.Join(directory, "same"), []byte("unchanged bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.Stat(filepath.Join(target, "same"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "obsolete"), []byte("candidate-only bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := restoreUpgradeDirectory(context.Background(), source, target, true); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(filepath.Join(target, "same"))
	if err != nil || !os.SameFile(before, after) || before.ModTime() != after.ModTime() {
		t.Fatal("matching file was rewritten unnecessarily", err)
	}
	if _, err := os.Stat(filepath.Join(target, "obsolete")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("obsolete candidate data was retained", err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("external bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(target, "link")); err != nil {
		t.Fatal(err)
	}
	if err := restoreUpgradeDirectory(context.Background(), source, target, true); err == nil || !strings.Contains(err.Error(), "links or special files") {
		t.Fatal("restore followed an unexpected link", err)
	}
	if data, err := os.ReadFile(outside); err != nil || !bytes.Equal(data, []byte("external bytes")) {
		t.Fatal("restore changed an external file", err)
	}
}

func TestUpgradeFileValidationRefusesNonDirectoriesAndCancellation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ordinary-file")
	if err := os.WriteFile(file, []byte("operator bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := restoreUpgradeDirectory(context.Background(), t.TempDir(), filepath.Join(file, "child"), true); err == nil {
		t.Fatal("file reconciliation treated an ordinary file as a destination directory")
	}
	contents, err := os.ReadFile(file)
	if err != nil || string(contents) != "operator bytes" {
		t.Fatal("invalid destination changed unrelated bytes", err)
	}
	directory, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	regular, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer regular.Close()
	if equal, err := equalUpgradeFiles(directory, regular); err == nil || equal {
		t.Fatal("file comparison accepted a directory as regular recovery input", equal, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := validateUpgradeDirectory(ctx, os.DirFS(t.TempDir())); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled directory validation was acknowledged as complete", err)
	}
}

func TestUpgradeFileRestoreRepairsPrivateStateWithoutChangingReadOnlyPackages(t *testing.T) {
	for _, private := range []bool{false, true} {
		t.Run(map[bool]string{false: "package files", true: "private state"}[private], func(t *testing.T) {
			source, target := t.TempDir(), t.TempDir()
			for _, directory := range []string{source, target} {
				if err := os.Mkdir(filepath.Join(directory, "nested"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(directory, "nested", "file"), []byte("matching bytes"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if err := restoreUpgradeDirectory(context.Background(), source, target, private); err != nil {
				t.Fatal(err)
			}
			file, err := os.Stat(filepath.Join(target, "nested", "file"))
			if err != nil {
				t.Fatal(err)
			}
			directory, err := os.Stat(filepath.Join(target, "nested"))
			if err != nil {
				t.Fatal(err)
			}
			fileMode, directoryMode := os.FileMode(0644), os.FileMode(0755)
			if private {
				fileMode, directoryMode = 0600, 0700
			}
			if file.Mode().Perm() != fileMode || directory.Mode().Perm() != directoryMode {
				t.Fatal("restored privacy or read-only package permissions changed incorrectly", file.Mode(), directory.Mode())
			}
		})
	}
}
