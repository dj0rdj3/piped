package recovery

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"piped/internal/config"
	"piped/internal/store"
)

const restoreJournal = ".piped-restore-pending"

type restoreIntent struct {
	Format         int    `json:"format"`
	ID             string `json:"id"`
	SnapshotSHA256 string `json:"snapshot_sha256"`
}

func newRestoreIntent(snapshotHash string) restoreIntent {
	random := make([]byte, 32)
	_, _ = rand.Read(random)
	return restoreIntent{Format: 1, ID: hex.EncodeToString(random), SnapshotSHA256: snapshotHash}
}

func (intent restoreIntent) validate() error {
	if intent.Format != 1 {
		return ErrArchive
	}
	for _, value := range []string{intent.ID, intent.SnapshotSHA256} {
		decoded, err := hex.DecodeString(value)
		if err != nil || len(decoded) != 32 {
			return ErrArchive
		}
	}
	return nil
}

func publishServerRestore(ctx context.Context, stage, destination, snapshotID string, target store.Config) error {
	// The private journal and authenticated logical snapshot survive a crash after
	// filesystem publication but before acknowledgement of the SQL COMMIT.
	intent := newRestoreIntent(snapshotID)
	if err := writeRestoreJournal(stage, intent); err != nil {
		return err
	}
	db, err := store.OpenRestoreDatabase(ctx, target, intent.ID)
	if err != nil {
		return err
	}
	defer db.Close()
	snapshot, err := os.Open(filepath.Join(stage, "database.jsonl.gz")) // #nosec G304 -- Fixed authenticated snapshot in private staging.
	if err != nil {
		return err
	}
	defer snapshot.Close()
	decodedSnapshot, err := gzip.NewReader(snapshot)
	if err != nil {
		return ErrArchive
	}
	defer decodedSnapshot.Close()
	err = db.ImportSnapshot(ctx, &snapshotBudgetReader{input: decodedSnapshot, remaining: maxRecoveryBytes}, intent.ID, func() error {
		if err := syncDirectory(stage); err != nil {
			return err
		}
		if err := os.Rename(stage, destination); err != nil {
			return err
		}
		return syncDirectory(filepath.Dir(destination))
	})
	if err != nil {
		return errors.New("server database restore could not complete; if the installation was published, restart Piped to reconcile its recovery journal")
	}
	return finishRestore(destination)
}

// Resume reconciles only a private, previously published restore journal. It
// runs before any service or plugin starts and never replays remote scripts.
func Resume(ctx context.Context, envFile string) error {
	return resume(ctx, envFile, store.OpenRestoreDatabase)
}

// Keep database acquisition explicit so coordinator failure contracts can use
// real stores that become unavailable after startup, without mutable globals.
func resume(ctx context.Context, envFile string, openDatabase func(context.Context, store.Config, string) (*store.Store, error)) error {
	directory := filepath.Dir(envFile)
	root, err := os.OpenRoot(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(restoreJournal)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return ErrArchive
	}
	data, err := root.ReadFile(restoreJournal)
	if err != nil {
		return err
	}
	var intent restoreIntent
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&intent); err != nil {
		return ErrArchive
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return ErrArchive
	}
	if err := intent.validate(); err != nil {
		return err
	}
	settings, err := config.LoadFileConfiguration(envFile)
	if err != nil {
		return err
	}
	if err := checkEnvironment(envFile, settings); err != nil {
		return err
	}
	if settings.DatabaseDriver == "sqlite" {
		return errors.New("a pending server restore cannot use SQLite configuration")
	}
	db, err := openDatabase(ctx, store.Config{Driver: settings.DatabaseDriver, Path: settings.DatabasePath, DSN: settings.DatabaseDSN}, intent.ID)
	if err != nil {
		return err
	}
	defer db.Close()
	committed, err := db.RestoredSnapshot(ctx)
	if err != nil {
		return err
	}
	if committed != intent.ID {
		snapshot, err := root.Open("database.jsonl.gz")
		if err != nil {
			return err
		}
		defer snapshot.Close()
		digest := sha256.New()
		if _, err := io.Copy(digest, snapshot); err != nil {
			return err
		}
		if !strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), intent.SnapshotSHA256) {
			return ErrArchive
		}
		if _, err := snapshot.Seek(0, io.SeekStart); err != nil {
			return err
		}
		decodedSnapshot, err := gzip.NewReader(snapshot)
		if err != nil {
			return ErrArchive
		}
		defer decodedSnapshot.Close()
		if err := db.ImportSnapshot(ctx, &snapshotBudgetReader{input: decodedSnapshot, remaining: maxRecoveryBytes}, intent.ID, nil); err != nil {
			return err
		}
	}
	if err := db.VerifyVault(ctx, settings.Vault); err != nil {
		return err
	}
	return finishRestore(directory)
}

func finishRestore(directory string) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range []string{"database.jsonl.gz", "piped.db", "piped.db-wal", "piped.db-shm"} {
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := syncDirectory(directory); err != nil {
		return err
	}
	if err := root.Remove(restoreJournal); err != nil {
		return err
	}
	return syncDirectory(directory)
}

func writeRestoreJournal(directory string, intent restoreIntent) error {
	if err := intent.validate(); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(directory, restoreJournal), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600) // #nosec G304 -- Fixed journal in private staging; exclusive creation rejects control-file collisions.
	if err != nil {
		return err
	}
	// The versioned intent contains only fixed JSON scalar fields.
	data, _ := json.Marshal(intent)
	_, writeErr := file.Write(data)
	return errors.Join(writeErr, file.Sync(), file.Close())
}
