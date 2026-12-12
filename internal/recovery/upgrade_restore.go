package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
	"piped/internal/capacity"
	"piped/internal/config"
	"piped/internal/store"
)

var ErrUpgradeCommitted = errors.New("this upgrade is committed; its earlier checkpoint cannot replace acknowledged writes")

// BeginUpgradeRollback serializes the direction decision with commit before the
// updater stops a candidate. An uncertain commit acknowledgement cannot race a
// later rollback decision and reopen writes while containers are being replaced.
func BeginUpgradeRollback(ctx context.Context, envFile string) error {
	return changeUpgrade(ctx, envFile, func(_ context.Context, root *os.Root, settings *config.Configuration, document []byte, state upgradeState) error {
		if state.Phase == "committed" {
			return ErrUpgradeCommitted
		}
		if state.Phase != "ready" {
			return nil
		}
		state.Phase = "rollback_pending"
		return writeUpgradeState(root, "current", settings, document, state)
	})
}

// RollbackUpgrade restores only an uncommitted operation in the same installation.
// The verified candidate executes this command because it knows both migration
// prefixes, including tables added by its own release. The write guard stays in
// place until the previous application and updater are both ready.
func RollbackUpgrade(ctx context.Context, envFile string) error {
	return changeUpgrade(ctx, envFile, func(ctx context.Context, root *os.Root, settings *config.Configuration, document []byte, state upgradeState) error {
		if state.Phase == "committed" {
			return ErrUpgradeCommitted
		}
		if state.Phase == "rolled_back" {
			return store.ReleaseUpdateGuard(ctx, upgradeStoreConfig(settings))
		}
		if state.Phase == "restored" {
			return nil
		}
		if state.Phase == "creating" {
			// No replacement can be started before verified readiness is durable.
			// SQL COMMIT may have succeeded even if its acknowledgement was lost.
			if err := store.ReleaseUpdateGuard(ctx, upgradeStoreConfig(settings)); err != nil {
				return err
			}
			if err := root.Remove(state.ID + ".piped-backup"); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			state.Phase, state.ArchiveSHA256 = "rolled_back", ""
			return writeUpgradeState(root, "current", settings, document, state)
		}
		schema, err := store.SchemaFingerprint()
		if err != nil {
			return err
		}
		if schema != state.TargetSchema {
			return errors.New("restore requires the verified candidate application that knows the upgraded schema")
		}
		return restoreUpgrade(ctx, root, settings, document, state)
	})
}

func upgradeStoreConfig(settings *config.Configuration) store.Config {
	return store.Config{Driver: settings.DatabaseDriver, DSN: settings.DatabaseDSN, Path: settings.DatabasePath}
}

func changeUpgrade(ctx context.Context, envFile string, action func(context.Context, *os.Root, *config.Configuration, []byte, upgradeState) error) error {
	settings, document, err := config.LoadConfigurationDocument(envFile)
	if err != nil {
		return err
	}
	defer clear(document)
	if err := ValidateInstallationPaths(settings, envFile); err != nil {
		return err
	}
	root, err := openUpgradeRoot(settings, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil // Recovery of a journal created before checkpoints were supported.
	}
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
	state, err := readUpgradeState(root, "current", settings, document)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	ctx, err = store.WithUpdateAuthority(ctx, state.Authority)
	if err != nil {
		return err
	}
	if capacity.FromContext(ctx) == nil {
		watched, cancel := context.WithCancel(ctx)
		defer cancel()
		ctx = capacity.WithMonitor(watched, capacity.Watch(watched, settings.MinimumFreeDiskMiB, settings.DataDirectory, settings.PluginDirectory, settings.PluginDataDirectory))
	}
	return action(ctx, root, settings, document, state)
}

func restoreUpgrade(ctx context.Context, root *os.Root, settings *config.Configuration, document []byte, state upgradeState) error {
	if _, err := verifyUpgradeBackup(ctx, root, state); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Join(settings.DataDirectory, upgradeDirectory), ".restore-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	archive, err := root.OpenFile(state.ID+".piped-backup", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer archive.Close()
	passphrase := []byte(state.Passphrase)
	defer clear(passphrase)
	if err := decryptArchive(ctx, archive, stage, passphrase); err != nil {
		return err
	}
	if err := validateUpgradeArchive(ctx, stage, settings, document, state); err != nil {
		return err
	}
	state.Phase = "restoring"
	if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
		return err
	}
	snapshot, err := os.Open(filepath.Join(stage, "database.jsonl.gz")) // #nosec G304 -- Fixed authenticated member in private staging.
	if err != nil {
		return err
	}
	defer snapshot.Close()
	if err := store.RestoreUpdateSnapshot(ctx, upgradeStoreConfig(settings), snapshot); err != nil {
		return err
	}
	for _, directory := range []struct{ prefix, destination string }{{"plugins", settings.PluginDirectory}, {"plugin-data", settings.PluginDataDirectory}} {
		if err := restoreUpgradeDirectory(ctx, filepath.Join(stage, directory.prefix), directory.destination, directory.prefix == "plugin-data"); err != nil {
			return err
		}
	}
	if settings.PluginCAFile != "" {
		if err := restoreUpgradeSingleFile(ctx, stage, "trusted-ca.pem", settings.PluginCAFile); err != nil {
			return err
		}
	}
	if err := restoreUpgradeOfficialFiles(ctx, stage, settings.DataDirectory); err != nil {
		return err
	}
	state.Phase = "restored"
	return writeUpgradeState(root, "current", settings, document, state)
}

func validateUpgradeArchive(ctx context.Context, stage string, settings *config.Configuration, document []byte, state upgradeState) error {
	metadata, err := os.ReadFile(filepath.Join(stage, "manifest.json")) // #nosec G304 -- Fixed authenticated member in private staging.
	if err != nil || len(metadata) > 64*1024 {
		return ErrArchive
	}
	var manifest Manifest
	decoder := json.NewDecoder(bytes.NewReader(metadata))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil || decoder.Decode(new(any)) != io.EOF || manifest.Format != 2 || manifest.Release != state.Source || manifest.Database.Schema != state.SourceSchema {
		return ErrArchive
	}
	if err := store.ValidateSnapshotVersion(manifest.Database); err != nil {
		return err
	}
	snapshot, err := os.Open(filepath.Join(stage, "database.jsonl.gz")) // #nosec G304 -- Fixed authenticated member in private staging.
	if err != nil {
		return err
	}
	defer snapshot.Close()
	version, err := store.ValidateUpdateSnapshot(ctx, snapshot)
	if err != nil {
		return err
	}
	if version.Format != manifest.Database.Format || version.Driver != manifest.Database.Driver || version.Schema != manifest.Database.Schema || !slices.Equal(version.Migrations, manifest.Database.Migrations) {
		return ErrArchive
	}
	archived, err := os.ReadFile(filepath.Join(stage, "configuration.env")) // #nosec G304 -- Fixed authenticated configuration in private staging.
	if err != nil {
		return err
	}
	defer clear(archived)
	if !bytes.Equal(archived, document) {
		return errUpgradeConfiguration
	}
	return validateArchivedCA(stage, settings.PluginCAFile != "")
}

func restoreUpgradeOfficialFiles(ctx context.Context, stage, directory string) error {
	archived, err := os.OpenRoot(filepath.Join(stage, "official"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if archived != nil {
		defer archived.Close()
	}
	target, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer target.Close()
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, ".piped-plugins-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		if archived != nil {
			if _, err := archived.Lstat(name); err == nil {
				continue
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err := target.Remove(name); err != nil {
			return err
		}
	}
	if archived != nil {
		files, err := os.ReadDir(filepath.Join(stage, "official"))
		if err != nil {
			return err
		}
		for _, entry := range files {
			if err := copyUpgradeFile(ctx, archived, entry.Name(), target, entry.Name(), directory, true); err != nil {
				return err
			}
		}
	}
	return syncDirectory(directory)
}

// CommitUpgrade is called only after both halves of the deployment are ready.
// Persist the irreversible decision before releasing the SQL guard. A failed
// cleanup can be retried; it must never roll back later acknowledged writes.
func CommitUpgrade(ctx context.Context, envFile, version string) error {
	return changeUpgrade(ctx, envFile, func(ctx context.Context, root *os.Root, settings *config.Configuration, document []byte, state upgradeState) error {
		expected, completed := state.Target, "committed"
		if state.Phase == "restored" || state.Phase == "rolled_back" {
			expected, completed = state.Source, "rolled_back"
		}
		if expected != version || state.Phase != "ready" && state.Phase != "restored" && state.Phase != "committed" && state.Phase != "rolled_back" {
			return errors.New("update checkpoint is not ready to commit this application version")
		}
		state.Phase = completed
		if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
			return err
		}
		if err := store.ReleaseUpdateGuard(ctx, upgradeStoreConfig(settings)); err != nil {
			return errors.Join(ErrUpgradeCommitted, err)
		}
		return nil
	})
}
