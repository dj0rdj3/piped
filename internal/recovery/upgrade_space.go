package recovery

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"

	"piped/internal/capacity"
	"piped/internal/config"
	"piped/internal/store"
)

type checkpointSpace struct{ bytes, files uint64 }

func (space *checkpointSpace) addEntry(entry fs.DirEntry) error {
	info, err := entry.Info()
	if err != nil {
		return errors.New("checkpoint file metadata is unavailable")
	}
	return space.add(info.Size(), info.Mode())
}

func (space *checkpointSpace) add(size int64, mode fs.FileMode) error {
	if !mode.IsRegular() || size < 0 || space.files >= maxRecoveryFiles {
		return errors.New("checkpoint preflight requires bounded regular plugin files")
	}
	bytes := uint64(size) // #nosec G115 -- Negative file sizes are rejected above.
	if bytes > uint64(maxRecoveryBytes)-space.bytes {
		return errors.New("plugin files exceed the recovery size limit")
	}
	space.bytes += bytes
	space.files++
	return nil
}

func (space checkpointSpace) needed(databaseBytes uint64) (uint64, error) {
	if databaseBytes > uint64(maxRecoveryBytes) {
		return 0, errors.New("database is too large to estimate checkpoint workspace safely")
	}
	// A compressed SQL spool plus its encrypted archive, file framing, and
	// incompressible plugin data. Bounded inputs keep this arithmetic in range.
	return databaseBytes*4 + space.bytes + space.bytes/10 + space.files*2048 + 16*1024*1024, nil
}

// PreflightUpgradeSpace reads metadata while the old app is still running. It
// never opens a writable database, creates a journal or acquires ownership.
// Concurrent changes and compression make this advisory: the offline checkpoint
// still checks every write and must verify completely before replacement.
func PreflightUpgradeSpace(ctx context.Context, envFile string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	settings, err := config.LoadConfiguration(envFile)
	if err != nil {
		return errors.New("checkpoint preflight could not read the private configuration")
	}
	if settings.MinimumFreeDiskMiB == 0 {
		return nil
	}
	if err := ValidateInstallationPaths(settings, envFile); err != nil {
		return errors.New("checkpoint preflight requires separate configuration, database and plugin paths")
	}
	databaseBytes, err := store.InspectSnapshotSize(ctx, upgradeStoreConfig(settings))
	if err != nil {
		return err
	}
	space := checkpointSpace{files: 3} // Manifest, configuration and SQL snapshot.
	if settings.PluginCAFile != "" {
		data, err := config.ReadPluginCAFile(settings.PluginCAFile)
		if err != nil {
			return errors.New("checkpoint preflight could not read the configured CA")
		}
		// The validated CA is bounded to 1 MiB and precedes all variable files.
		space.bytes = uint64(len(data))
		space.files++
	}
	for _, directory := range []string{settings.PluginDirectory, settings.PluginDataDirectory} {
		if directory == "" {
			continue
		}
		root, err := os.OpenRoot(directory)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return errors.New("plugin files could not be inspected before checkpoint")
		}
		err = fs.WalkDir(root.FS(), ".", func(_ string, entry fs.DirEntry, walkErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if walkErr != nil {
				return errors.New("plugin files changed or became unavailable during checkpoint preflight")
			}
			if entry.IsDir() {
				return nil
			}
			return space.addEntry(entry)
		})
		_ = root.Close()
		if err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(settings.DataDirectory)
	if err != nil {
		return errors.New("checkpoint data directory is unavailable")
	}
	defer root.Close()
	directory, err := root.Open(".")
	if err != nil {
		return errors.New("checkpoint directory metadata is unavailable")
	}
	defer directory.Close()
	entries, err := directory.ReadDir(maxRecoveryFiles + 1)
	if err != nil && !errors.Is(err, io.EOF) || len(entries) > maxRecoveryFiles {
		return errors.New("checkpoint directory metadata is unavailable")
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".piped-plugins-") && strings.HasSuffix(entry.Name(), ".json") {
			if err := space.addEntry(entry); err != nil {
				return err
			}
		}
	}
	// Allow for a compressed SQL spool plus its encrypted archive, file framing,
	// and incompressible plugin data. This is deliberately conservative without
	// reading file contents or scanning every database row before downtime.
	needed, err := space.needed(databaseBytes)
	if err != nil {
		return err
	}
	return capacity.RequireSpaceWithReserve(ctx, settings.DataDirectory, needed, settings.MinimumFreeDiskMiB)
}
