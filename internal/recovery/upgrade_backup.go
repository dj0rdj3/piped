package recovery

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
	"piped/internal/capacity"
	"piped/internal/config"
	"piped/internal/store"
)

// PrepareUpgrade runs only after the old application has stopped. The archive
// is encrypted with a random passphrase protected by the deployment key; it is
// not a replacement for the operator's independently protected CLI exports.
func PrepareUpgrade(ctx context.Context, envFile, source, target, targetSchema string) error {
	settings, document, err := config.LoadConfigurationDocument(envFile)
	if err != nil {
		return err
	}
	defer clear(document)
	if err := ValidateInstallationPaths(settings, envFile); err != nil {
		return err
	}
	root, err := openUpgradeRoot(settings, true)
	if err != nil {
		return err
	}
	defer root.Close()
	release, err := lockUpgrade(root)
	if err != nil {
		return err
	}
	defer release()
	if err := cleanupUpgradeStages(root); err != nil {
		return err
	}
	previous, previousErr := readUpgradeState(root, "current", settings, document)
	if previousErr == nil || errors.Is(previousErr, errUpgradeConfiguration) {
		if previous.Phase != "committed" && previous.Phase != "rolled_back" {
			return errors.New("an earlier update checkpoint still requires recovery")
		}
		// Finish an interrupted commit before replacing its authority. Reading a
		// published rename does not prove that the previous directory sync ended.
		if err := syncDirectory(filepath.Join(settings.DataDirectory, upgradeDirectory)); err != nil {
			return err
		}
		previousContext, err := store.WithUpdateAuthority(ctx, previous.Authority)
		if err != nil {
			return err
		}
		if err := store.ReleaseUpdateGuard(previousContext, upgradeStoreConfig(settings)); err != nil {
			return err
		}
		if previous.ArchiveSHA256 != "" {
			// Retain the last verified backup even if a later preparation fails.
			if err := root.Rename("current", "previous"); err != nil {
				return err
			}
		}
	} else if !errors.Is(previousErr, os.ErrNotExist) {
		return previousErr
	}
	schema, err := store.SchemaFingerprint()
	if err != nil {
		return err
	}
	state := upgradeState{UpgradeStatus: UpgradeStatus{ID: upgradeRandom(), Source: source, Target: target, SourceSchema: schema, TargetSchema: targetSchema, Phase: "creating"}, Format: 1, Binding: upgradeDigest(document), Authority: upgradeRandom(), Passphrase: upgradeRandom()}
	ctx, err = store.WithUpdateAuthority(ctx, state.Authority)
	if err != nil {
		return err
	}
	if capacity.FromContext(ctx) == nil {
		watched, cancel := context.WithCancel(ctx)
		defer cancel()
		ctx = capacity.WithMonitor(watched, capacity.Watch(watched, settings.MinimumFreeDiskMiB, settings.DataDirectory))
	}
	configuration := store.Config{Driver: settings.DatabaseDriver, DSN: settings.DatabaseDSN, Path: settings.DatabasePath}
	version, err := store.InspectDatabaseVersion(ctx, configuration)
	if err != nil {
		return err
	}
	if version.Pending != 0 || version.Schema != state.SourceSchema {
		return errors.New("update checkpoint requires the matching source application schema")
	}
	db, err := store.OpenDatabase(ctx, configuration)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.VerifyVault(ctx, settings.Vault); err != nil {
		return err
	}
	// Refuse a wrong database or key before encrypting installation state with
	// it. The operation is still durable before any checkpoint guard is claimed.
	if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Join(settings.DataDirectory, upgradeDirectory), ".backup-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	snapshot, err := os.OpenFile(filepath.Join(stage, "database.jsonl.gz"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600) // #nosec G304 -- Fixed file in a newly created private staging directory.
	if err != nil {
		return err
	}
	defer snapshot.Close()
	compressed := gzip.NewWriter(&capacity.Writer{Context: ctx, Directory: stage, Output: snapshot})
	defer compressed.Close()
	err = db.ExportUpdateSnapshot(ctx, &snapshotBudgetWriter{output: compressed, remaining: maxRecoveryBytes}, func(version store.DatabaseVersion) error {
		if err := compressed.Close(); err != nil {
			return err
		}
		if _, err := snapshot.Seek(0, io.SeekStart); err != nil {
			return err
		}
		info, err := snapshot.Stat()
		if err != nil {
			return err
		}
		return sealUpgradeBackup(ctx, root, settings, document, state, version, snapshot, info.Size())
	})
	if err != nil {
		return err
	}
	// A complete readback verifies authentication, ordering and the final frame
	// without extracting another plaintext copy of the installation onto disk.
	state.ArchiveSHA256, err = verifyUpgradeBackup(ctx, root, state)
	if err != nil {
		return err
	}
	state.Phase = "ready"
	if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
		return err
	}
	return pruneUpgradeBackups(root, settings, document, state)
}

func lockUpgrade(root *os.Root) (func(), error) {
	file, err := root.OpenFile("operation.lock", os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		_ = file.Close()
		return nil, errors.New("update checkpoint lock must be a private regular file")
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close() // No lock was acquired and this empty file has no pending writes.
		return nil, errors.New("another process is managing this update checkpoint")
	}
	return func() { _ = file.Close() }, nil // Closing the descriptor releases its process lock.
}

func sealUpgradeBackup(ctx context.Context, root *os.Root, settings *config.Configuration, document []byte, state upgradeState, version store.DatabaseVersion, snapshot io.Reader, size int64) error {
	file, err := root.OpenFile(state.ID+".piped-backup", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	reader, writer := io.Pipe()
	finished := make(chan error, 1)
	go func() {
		err := writeArchive(ctx, writer, document, settings, Manifest{Format: 2, Release: state.Source, Database: version}, snapshot, size)
		_ = writer.CloseWithError(err)
		finished <- err
	}()
	passphrase := []byte(state.Passphrase)
	defer clear(passphrase)
	err = sealArchive(ctx, &capacity.Writer{Context: ctx, Directory: filepath.Join(settings.DataDirectory, upgradeDirectory), Output: file}, reader, passphrase)
	_ = reader.CloseWithError(err)
	if err := errors.Join(err, <-finished); err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

func verifyUpgradeBackup(ctx context.Context, root *os.Root, state upgradeState) (string, error) {
	file, err := root.OpenFile(state.ID+".piped-backup", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > maxEncryptedRecoveryBytes {
		return "", ErrArchive
	}
	digest := sha256.New()
	passphrase := []byte(state.Passphrase)
	defer clear(passphrase)
	if err := openArchive(ctx, io.Discard, io.TeeReader(file, digest), passphrase); err != nil {
		return "", err
	}
	actual := hex.EncodeToString(digest.Sum(nil))
	if state.ArchiveSHA256 != "" && state.ArchiveSHA256 != actual {
		return "", ErrArchive
	}
	return actual, nil
}

func pruneUpgradeBackups(root *os.Root, settings *config.Configuration, document []byte, current upgradeState) error {
	previous, err := readUpgradeState(root, "previous", settings, document)
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errUpgradeConfiguration) {
		return err
	}
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	changed := false
	for {
		entries, err := directory.ReadDir(64)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for _, entry := range entries {
			id, backup := strings.CutSuffix(entry.Name(), ".piped-backup")
			if backup && upgradeHex(id) && id != current.ID && id != previous.ID {
				if err := root.Remove(entry.Name()); err != nil {
					return err
				}
				changed = true
			}
		}
		if errors.Is(err, io.EOF) {
			if changed {
				return directory.Sync()
			}
			return nil
		}
	}
}
