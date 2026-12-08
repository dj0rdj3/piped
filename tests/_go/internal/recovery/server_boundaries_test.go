package recovery

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/config"
	"piped/internal/store"
	"piped/tests/testdatabase"
)

func TestServerPublicationFailuresRetainRecoveryIntentWithoutPublishing(t *testing.T) {
	ctx := context.Background()
	// Journal creation must fail before opening any destination database.
	stage := t.TempDir()
	if err := writeRestoreJournal(stage, newRestoreIntent(strings.Repeat("a", 64))); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "unpublished")
	if err := publishServerRestore(ctx, stage, destination, strings.Repeat("b", 64), store.Config{Driver: "unsupported"}); err == nil {
		t.Fatal("journal collision ignored")
	}
	if err := publishServerRestore(ctx, t.TempDir(), destination, strings.Repeat("b", 64), store.Config{Driver: "unsupported"}); err == nil {
		t.Fatal("invalid destination accepted")
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("rejected publication changed destination", err)
	}
	driver, _ := testdatabase.Settings(t)
	if driver == "sqlite" {
		return
	}
	for _, scenario := range []string{"missing-snapshot", "invalid-gzip", "invalid-rows", "rename-collision"} {
		t.Run(scenario, func(t *testing.T) {
			driver, dsn := testdatabase.Settings(t)
			target := store.Config{Driver: driver, DSN: dsn}
			stage := t.TempDir()
			destination := filepath.Join(t.TempDir(), "destination")
			if scenario != "missing-snapshot" {
				var encoded bytes.Buffer
				if scenario == "invalid-gzip" {
					encoded.WriteString("invalid compression")
				} else {
					writer := gzip.NewWriter(&encoded)
					if scenario == "invalid-rows" {
						if _, err := writer.Write([]byte("{invalid\n")); err != nil {
							t.Fatal(err)
						}
					}
					if err := writer.Close(); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(stage, "database.jsonl.gz"), encoded.Bytes(), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "rename-collision" {
				if err := os.Mkdir(destination, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(destination, "untouched"), []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := publishServerRestore(ctx, stage, destination, strings.Repeat("a", 64), target); err == nil {
				t.Fatal("invalid publication acknowledged", scenario)
			}
			if _, err := os.Stat(filepath.Join(stage, restoreJournal)); err != nil {
				t.Fatal("failed server publication discarded recovery intent", err)
			}
			db, err := store.OpenDatabase(ctx, target)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if initialized, err := db.HasUsers(ctx); err != nil || initialized {
				t.Fatal("failed publication imported partial data", err)
			}
			if marker, err := db.RestoredSnapshot(ctx); err != nil || marker != "" {
				t.Fatal("failed publication recorded a committed restore", err)
			}
			if scenario == "rename-collision" {
				data, err := os.ReadFile(filepath.Join(destination, "untouched"))
				if err != nil || string(data) != "original" {
					t.Fatal("failed rename replaced destination", err)
				}
			} else if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed operation published files", err)
			}
		})
	}
}

func TestResumeRejectsUnavailableConfigurationAndDestination(t *testing.T) {
	ctx := context.Background()
	notDirectory := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDirectory, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Resume(ctx, filepath.Join(notDirectory, ".env")); err == nil {
		t.Fatal("non-directory installation accepted")
	}
	for _, scenario := range []string{"invalid-configuration", "invalid-destination"} {
		directory := t.TempDir()
		env := filepath.Join(directory, ".env")
		if err := writeRestoreJournal(directory, newRestoreIntent(strings.Repeat("a", 64))); err != nil {
			t.Fatal(err)
		}
		data := []byte("PIPED_ENCRYPTION_KEY=invalid\n")
		if scenario == "invalid-destination" {
			if err := config.GenerateEnv(env); err != nil {
				t.Fatal(err)
			}
			var err error
			data, err = os.ReadFile(env)
			if err != nil {
				t.Fatal(err)
			}
			data = bytes.ReplaceAll(data, []byte("PIPED_DATABASE_DRIVER=sqlite"), []byte("PIPED_DATABASE_DRIVER=unsupported"))
		}
		if err := os.WriteFile(env, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := Resume(ctx, env); err == nil {
			t.Fatal("unavailable pending restore accepted", scenario)
		}
		if _, err := os.Stat(filepath.Join(directory, restoreJournal)); err != nil {
			t.Fatal("failed resume removed recovery intent", err)
		}
	}
}

func TestPendingServerRestoreRejectsMissingCorruptAndInvalidSnapshotWithoutCleanup(t *testing.T) {
	driver, _ := testdatabase.Settings(t)
	if driver == "sqlite" {
		t.Skip("server recovery failure matrix")
	}
	for _, scenario := range []string{"missing-snapshot", "snapshot-directory", "invalid-gzip", "invalid-rows", "wrong-vault"} {
		t.Run(scenario, func(t *testing.T) {
			driver, dsn := testdatabase.Settings(t)
			target := store.Config{Driver: driver, DSN: dsn}
			directory := t.TempDir()
			env := filepath.Join(directory, ".env")
			if err := config.GenerateEnv(env); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(env)
			if err != nil {
				t.Fatal(err)
			}
			data = bytes.ReplaceAll(data, []byte("PIPED_DATABASE_DRIVER=sqlite"), []byte("PIPED_DATABASE_DRIVER="+driver))
			data = bytes.ReplaceAll(data, []byte("PIPED_DATABASE_DSN=\n"), []byte("PIPED_DATABASE_DSN="+dsn+"\n"))
			if err := os.WriteFile(env, data, 0600); err != nil {
				t.Fatal(err)
			}
			var snapshot bytes.Buffer
			if scenario == "wrong-vault" {
				sourceEnv, _ := installationDatabase(t, "sqlite", "")
				settings, err := config.LoadConfiguration(sourceEnv)
				if err != nil {
					t.Fatal(err)
				}
				db, err := store.Open(context.Background(), settings.DatabasePath)
				if err != nil {
					t.Fatal(err)
				}
				writer := gzip.NewWriter(&snapshot)
				if err := db.ExportSnapshot(context.Background(), writer, nil); err != nil {
					t.Fatal(err)
				}
				if err := errors.Join(writer.Close(), db.Close()); err != nil {
					t.Fatal(err)
				}
			} else if scenario == "invalid-rows" {
				writer := gzip.NewWriter(&snapshot)
				if _, err := writer.Write([]byte("{invalid\n")); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				snapshot.WriteString("invalid compression")
			}
			digest := sha256.Sum256(snapshot.Bytes())
			if scenario == "snapshot-directory" {
				if err := os.Mkdir(filepath.Join(directory, "database.jsonl.gz"), 0700); err != nil {
					t.Fatal(err)
				}
			} else if scenario != "missing-snapshot" {
				if err := os.WriteFile(filepath.Join(directory, "database.jsonl.gz"), snapshot.Bytes(), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := writeRestoreJournal(directory, newRestoreIntent(hex.EncodeToString(digest[:]))); err != nil {
				t.Fatal(err)
			}
			if err := Resume(context.Background(), env); err == nil {
				t.Fatal("invalid pending restore acknowledged", scenario)
			}
			if _, err := os.Stat(filepath.Join(directory, restoreJournal)); err != nil {
				t.Fatal("failed resume discarded intent", err)
			}
			db, err := store.OpenDatabase(context.Background(), target)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if scenario != "wrong-vault" {
				if initialized, err := db.HasUsers(context.Background()); err != nil || initialized {
					t.Fatal("failed validation imported rows", err)
				}
			}
		})
	}
}

func TestResumeCannotAcknowledgeDatabaseLossAfterOpening(t *testing.T) {
	directory := t.TempDir()
	env := filepath.Join(directory, ".env")
	if err := config.GenerateEnv(env); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("PIPED_DATABASE_DRIVER=sqlite"), []byte("PIPED_DATABASE_DRIVER=postgres"))
	data = bytes.ReplaceAll(data, []byte("PIPED_DATABASE_DSN=\n"), []byte("PIPED_DATABASE_DSN=host=unused dbname=unused\n"))
	if err := os.WriteFile(env, data, 0600); err != nil {
		t.Fatal(err)
	}
	intent := newRestoreIntent(strings.Repeat("a", 64))
	if err := writeRestoreJournal(directory, intent); err != nil {
		t.Fatal(err)
	}
	reached := false
	err = resume(context.Background(), env, func(ctx context.Context, target store.Config, operation string) (*store.Store, error) {
		reached = true
		if target.Driver != "postgres" || operation != intent.ID {
			t.Error("resume lost operator selection or transaction identity")
		}
		db, err := store.Open(ctx, filepath.Join(t.TempDir(), "data", "fixture.db"))
		if err != nil {
			t.Fatal("database-loss fixture never opened its database", err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return db, nil
	})
	if !reached || err == nil {
		t.Fatal("resume acknowledged an unavailable database", reached, err)
	}
	if _, err := os.Stat(filepath.Join(directory, restoreJournal)); err != nil {
		t.Fatal("database loss discarded recovery intent", err)
	}
}

func TestPendingRestoreRefusesAmbientDestinationBeforeDatabaseLookup(t *testing.T) {
	directory := t.TempDir()
	env := filepath.Join(directory, ".env")
	if err := config.GenerateEnv(env); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("PIPED_DATABASE_DRIVER=sqlite"), []byte("PIPED_DATABASE_DRIVER=postgres"))
	data = bytes.ReplaceAll(data, []byte("PIPED_DATABASE_DSN=\n"), []byte("PIPED_DATABASE_DSN=selected-restore-target\n"))
	if err := os.WriteFile(env, data, 0600); err != nil {
		t.Fatal(err)
	}
	intent := newRestoreIntent(strings.Repeat("a", 64))
	if err := writeRestoreJournal(directory, intent); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_DATABASE_DSN", "ambient-source-must-not-connect")
	opened := false
	err = resume(context.Background(), env, func(context.Context, store.Config, string) (*store.Store, error) {
		opened = true
		return nil, errors.New("database lookup must not be reached")
	})
	if err == nil || opened || !strings.Contains(err.Error(), "environment settings override") || strings.Contains(err.Error(), "ambient-source-must-not-connect") {
		t.Fatal("pending restore used an ambient destination or disclosed it", opened, err)
	}
	if _, err := os.Stat(filepath.Join(directory, restoreJournal)); err != nil {
		t.Fatal("rejected ambient destination discarded recovery intent", err)
	}
}
