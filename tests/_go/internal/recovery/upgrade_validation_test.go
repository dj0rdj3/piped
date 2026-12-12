package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/store"
)

func TestUpgradeArchiveValidationRejectsIncompleteOrReboundContents(t *testing.T) {
	_, settings, document, root, state, ctx := preparedUpgrade(t)
	archive, err := root.Open(state.ID + ".piped-backup")
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	stage := t.TempDir()
	passphrase := []byte(state.Passphrase)
	defer clear(passphrase)
	if err := decryptArchive(ctx, archive, stage, passphrase); err != nil {
		t.Fatal(err)
	}
	if err := validateUpgradeArchive(ctx, stage, settings, document, state); err != nil {
		t.Fatal("complete authenticated archive failed its control", err)
	}
	manifestPath := filepath.Join(stage, "manifest.json")
	metadata, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var original Manifest
	if err := json.Unmarshal(metadata, &original); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"missing manifest", "oversized manifest", "invalid JSON", "trailing JSON", "unknown field", "archive format", "release", "schema", "database format", "snapshot format mismatch", "migration checksum", "database family", "snapshot missing", "snapshot damaged", "configuration missing", "configuration changed"} {
		t.Run(scenario, func(t *testing.T) {
			member, changed := "manifest.json", []byte(nil)
			manifest := original
			manifest.Database.Migrations = append([]store.MigrationVersion(nil), original.Database.Migrations...)
			missing := false
			switch scenario {
			case "missing manifest":
				missing = true
			case "oversized manifest":
				changed = bytes.Repeat([]byte(" "), 65537)
			case "invalid JSON":
				changed = []byte("{")
			case "trailing JSON":
				changed = append(append([]byte(nil), metadata...), []byte(" {}")...)
			case "unknown field":
				changed = bytes.Replace(metadata, []byte("{"), []byte(`{"unexpected":true,`), 1)
			case "archive format":
				manifest.Format = 1
			case "release":
				manifest.Release = "v9.0.0"
			case "schema":
				manifest.Database.Schema = strings.Repeat("a", 64)
			case "database format":
				manifest.Database.Format = 99
			case "snapshot format mismatch":
				manifest.Database.Format = 1
			case "migration checksum":
				manifest.Database.Migrations[0].Checksum = strings.Repeat("b", 64)
			case "database family":
				// MySQL and MariaDB share migrations. Both are independently valid
				// metadata, but a manifest cannot relabel the actual row stream.
				if manifest.Database.Driver == "mariadb" {
					manifest.Database.Driver = "mysql"
				} else {
					manifest.Database.Driver = "mariadb"
				}
			case "snapshot missing", "snapshot damaged":
				member, changed = "database.jsonl.gz", []byte("incomplete snapshot")
				missing = scenario == "snapshot missing"
			case "configuration missing", "configuration changed":
				member, changed = "configuration.env", []byte("different installation configuration")
				missing = scenario == "configuration missing"
			}
			if member == "manifest.json" && !missing && changed == nil {
				changed, err = json.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(stage, member)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				defer clear(before)
				if err := os.WriteFile(path, before, 0600); err != nil {
					t.Error("restore authenticated fixture member", err)
				}
			})
			if missing {
				err = os.Remove(path)
			} else {
				err = os.WriteFile(path, changed, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := validateUpgradeArchive(ctx, stage, settings, document, state); err == nil {
				t.Fatal("incomplete or rebound archive contents passed validation")
			}
		})
	}
	if err := validateUpgradeArchive(ctx, stage, settings, document, state); err != nil {
		t.Fatal("rejected data damaged the authenticated recovery fixture", err)
	}
}

func TestInterruptedUpgradePreparationReleasesOnlyItsOwnGuard(t *testing.T) {
	for _, scenario := range []string{"creating", "creating with missing archive", "creating with unavailable database", "rolled back", "committed"} {
		t.Run(scenario, func(t *testing.T) {
			envFile, settings, document, root, state, ctx := preparedUpgrade(t)
			switch scenario {
			case "rolled back":
				if err := RollbackUpgrade(ctx, envFile); err != nil {
					t.Fatal(err)
				}
				if err := CommitUpgrade(ctx, envFile, state.Source); err != nil {
					t.Fatal(err)
				}
			case "committed":
				if err := CommitUpgrade(ctx, envFile, state.Target); err != nil {
					t.Fatal(err)
				}
			default:
				// A lost SQL COMMIT acknowledgement can leave a live guard while
				// the journal still says creating. Replacement is never admitted.
				state.Phase, state.ArchiveSHA256 = "creating", ""
				if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
					t.Fatal(err)
				}
				if scenario == "creating with missing archive" {
					if err := root.Remove(state.ID + ".piped-backup"); err != nil {
						t.Fatal(err)
					}
				}
			}
			if scenario == "creating with unavailable database" {
				// Use cancellation instead of changing the destination or its DSN.
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				if err := RollbackUpgrade(cancelled, envFile); err == nil {
					t.Fatal("cleanup acknowledged a guard release without database access")
				}
				retained, err := readUpgradeState(root, "current", settings, document)
				if err != nil || retained.Phase != "creating" {
					t.Fatal("failed cleanup discarded retry authority", err)
				}
			}
			if scenario == "committed" {
				if err := BeginUpgradeRollback(ctx, envFile); !errors.Is(err, ErrUpgradeCommitted) {
					t.Fatal("a committed update admitted rollback", err)
				}
				return
			}
			if err := RollbackUpgrade(ctx, envFile); err != nil {
				t.Fatal("interrupted preparation cleanup could not complete", err)
			}
			if err := RollbackUpgrade(ctx, envFile); err != nil {
				t.Fatal("cleanup could not be retried", err)
			}
			retained, err := readUpgradeState(root, "current", settings, document)
			if err != nil || retained.Phase != "rolled_back" {
				t.Fatal("cleanup did not durably close the incomplete operation", err)
			}
			db, err := store.OpenDatabase(context.Background(), upgradeStoreConfig(settings))
			if err != nil {
				t.Fatal("successful cleanup left ordinary access fenced", err)
			}
			defer db.Close()
			if _, err := db.UserByName(context.Background(), "admin"); err != nil {
				t.Fatal("cleanup lost the original administrator", err)
			}
		})
	}
}

func TestInterruptedCheckpointCleanupRefusesUnexpectedArchiveDirectory(t *testing.T) {
	envFile, settings, document, root, state, ctx := preparedUpgrade(t)
	name := state.ID + ".piped-backup"
	if err := root.Rename(name, name+".retained"); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir(name, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(name+"/operator-note", []byte("preserve me"), 0600); err != nil {
		t.Fatal(err)
	}
	state.Phase, state.ArchiveSHA256 = "creating", ""
	if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
		t.Fatal(err)
	}
	if err := RollbackUpgrade(ctx, envFile); err == nil {
		t.Fatal("incomplete checkpoint cleanup discarded an unexpected directory")
	}
	if contents, err := root.ReadFile(name + "/operator-note"); err != nil || string(contents) != "preserve me" {
		t.Fatal("failed cleanup changed unrelated bytes", err)
	}
	if status, err := InspectUpgrade(envFile); err != nil || status.Phase != "creating" {
		t.Fatal("failed cleanup was acknowledged as complete", status.Phase, err)
	}
	if err := root.RemoveAll(name); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(name+".retained", name); err != nil {
		t.Fatal(err)
	}
	if err := RollbackUpgrade(ctx, envFile); err != nil {
		t.Fatal("cleanup could not be retried after resolving the unexpected object", err)
	}
}
