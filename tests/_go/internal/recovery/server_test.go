package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/auth"
	"piped/internal/config"
	"piped/internal/store"
	"piped/tests/testdatabase"
)

func TestPendingRestoreRejectsMalformedJournalAndLocalDatabase(t *testing.T) {
	ctx := context.Background()
	if err := Resume(ctx, filepath.Join(t.TempDir(), "absent", ".env")); err != nil {
		t.Fatal(err)
	}
	env, _ := installationDatabase(t, "sqlite", "")
	directory := filepath.Dir(env)
	if err := Resume(ctx, env); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		data string
		mode os.FileMode
	}{
		{"short", 0600}, {strings.Repeat("g", 64), 0600}, {strings.Repeat("a", 64), 0644}, {strings.Repeat("a", 64), 0600},
	} {
		journal := filepath.Join(directory, restoreJournal)
		if err := os.WriteFile(journal, []byte(fixture.data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(journal, fixture.mode); err != nil {
			t.Fatal(err)
		}
		if err := Resume(ctx, env); err == nil {
			t.Fatal("unsafe pending restore accepted", fixture.mode)
		}
		if _, err := os.Stat(filepath.Join(directory, "piped.db")); err != nil {
			t.Fatal("rejected journal removed database", err)
		}
	}
	intent := newRestoreIntent(strings.Repeat("a", 64))
	encoded, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{string(encoded), string(encoded) + " {}", strings.Replace(string(encoded), `"format":1`, `"format":999`, 1), strings.Repeat("x", 4097)} {
		if err := os.WriteFile(filepath.Join(directory, restoreJournal), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := Resume(ctx, env); err == nil {
			t.Fatal("pending server restore accepted invalid metadata or a SQLite destination")
		}
	}
}

func TestServerRestoreAndInterruptedPublicationReconcileBeforeStartup(t *testing.T) {
	driver, dsn := testdatabase.Settings(t)
	if driver == "sqlite" {
		t.Skip("server restore matrix")
	}
	ctx := context.Background()
	env, _ := installation(t)
	archive := filepath.Join(t.TempDir(), "encrypted-backup")
	passphrase := []byte("independent restore passphrase")
	if err := Export(ctx, env, archive, "v1.0.0-beta6", passphrase); err != nil {
		t.Fatal(err)
	}
	target := store.Config{Driver: driver, DSN: dsn}
	restoredEnv := filepath.Join(t.TempDir(), "restored", ".env")
	if err := Restore(ctx, archive, restoredEnv, passphrase, target); err != nil {
		t.Fatal(err)
	}
	assertRestoredServer(t, restoredEnv, target)
	directory := filepath.Dir(restoredEnv)
	db, err := store.OpenDatabase(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := db.RestoredSnapshot(ctx)
	db.Close()
	if err != nil || len(committed) != 64 {
		t.Fatal("missing durable restore identity", err)
	}
	// A lost acknowledgement may leave the journal after SQL committed. Cleanup
	// must succeed even when the snapshot was removed before a second crash.
	if err := writeRestoreJournal(directory, restoreIntent{Format: 1, ID: committed, SnapshotSHA256: strings.Repeat("b", 64)}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "piped.db"), []byte("staged validation database"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Resume(ctx, restoredEnv); err != nil {
		t.Fatal("committed restore did not resume", err)
	}
	assertRestoredServer(t, restoredEnv, target)

	retryDriver, retryDSN := testdatabase.Settings(t)
	retryTarget := store.Config{Driver: retryDriver, DSN: retryDSN}
	pending := t.TempDir()
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	err = decryptArchive(ctx, file, pending, passphrase)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := relocateConfiguration(pending, ".env", pending, retryTarget); err != nil {
		t.Fatal(err)
	}
	snapshot, err := os.ReadFile(filepath.Join(pending, "database.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(snapshot)
	id := hex.EncodeToString(hash[:])
	if err := writeRestoreJournal(pending, newRestoreIntent(id)); err != nil {
		t.Fatal(err)
	}
	// Corruption between publication and resumption cannot import any rows.
	if err := os.WriteFile(filepath.Join(pending, "database.jsonl.gz"), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Resume(ctx, filepath.Join(pending, ".env")); !errors.Is(err, ErrArchive) {
		t.Fatal("changed snapshot accepted", err)
	}
	if err := os.WriteFile(filepath.Join(pending, "database.jsonl.gz"), snapshot, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Resume(ctx, filepath.Join(pending, ".env")); err != nil {
		t.Fatal("uncommitted publication did not resume", err)
	}
	assertRestoredServer(t, filepath.Join(pending, ".env"), retryTarget)
	// A different restore of identical snapshot bytes must not mistake this
	// already populated destination's older commit token for its own success.
	if err := writeRestoreJournal(directory, newRestoreIntent(id)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "database.jsonl.gz"), snapshot, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Resume(ctx, restoredEnv); err == nil {
		t.Fatal("an earlier restore acknowledged a different pending operation")
	}
	for _, name := range []string{restoreJournal, "database.jsonl.gz"} {
		if err := os.Remove(filepath.Join(directory, name)); err != nil {
			t.Fatal(err)
		}
	}
	assertRestoredServer(t, restoredEnv, target)
	if err := Resume(ctx, filepath.Join(pending, ".env")); err != nil {
		t.Fatal("completed restore was not repeatable", err)
	}
}

func assertRestoredServer(t *testing.T, env string, target store.Config) {
	t.Helper()
	settings, err := config.LoadConfiguration(env)
	if err != nil {
		t.Fatal(err)
	}
	if settings.DatabaseDriver != target.Driver || settings.DatabaseDSN != target.DSN {
		t.Fatal("destination selection changed")
	}
	db, err := store.OpenDatabase(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.VerifyVault(context.Background(), settings.Vault); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.New(db).Login(context.Background(), "admin", "original admin password"); err != nil {
		t.Fatal("restored administrator login failed", err)
	}
	for _, name := range []string{restoreJournal, "database.jsonl.gz", "piped.db"} {
		if _, err := os.Stat(filepath.Join(filepath.Dir(env), name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("temporary restore file retained", name, err)
		}
	}
}

func TestRestoreJournalIsPrivateExclusiveAndSyncedBeforePublication(t *testing.T) {
	directory := t.TempDir()
	intent := newRestoreIntent(strings.Repeat("a", 64))
	if err := writeRestoreJournal(directory, intent); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, restoreJournal)
	data, err := os.ReadFile(path)
	var actual restoreIntent
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &actual); err != nil || actual != intent {
		t.Fatal("journal content", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("journal permissions", err)
	}
	if err := writeRestoreJournal(directory, newRestoreIntent(strings.Repeat("b", 64))); err == nil {
		t.Fatal("existing recovery intent overwritten")
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &actual); err != nil || actual != intent {
		t.Fatal("failed journal replacement changed durable identity", err)
	}
}

func TestRestoreIntentSeparatesOperationIdentityFromSnapshotIntegrity(t *testing.T) {
	hash := strings.Repeat("a", 64)
	first, second := newRestoreIntent(hash), newRestoreIntent(hash)
	if first.ID == second.ID || first.SnapshotSHA256 != hash || second.SnapshotSHA256 != hash {
		t.Fatal("identical data reused a restore transaction identity")
	}
	for _, intent := range []restoreIntent{{Format: 999, ID: first.ID, SnapshotSHA256: hash}, {Format: 1, ID: "not-hex", SnapshotSHA256: hash}, {Format: 1, ID: first.ID, SnapshotSHA256: "bad"}} {
		if err := writeRestoreJournal(t.TempDir(), intent); !errors.Is(err, ErrArchive) {
			t.Fatal("invalid recovery intent accepted", err)
		}
	}
}
