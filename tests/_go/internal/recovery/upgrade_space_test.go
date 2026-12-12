package recovery

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/capacity"
	"piped/internal/config"
	"piped/internal/store"
)

func TestCheckpointSpaceEstimateBoundsMetadataAndAccountsForSpoolAndFraming(t *testing.T) {
	space := checkpointSpace{files: 3}
	if err := space.add(100, 0600); err != nil {
		t.Fatal(err)
	}
	if value, err := space.needed(1000); err != nil || value != 16*1024*1024+4000+110+4*2048 {
		t.Fatal("estimate omitted workspace or framing", value, err)
	}
	for _, item := range []struct {
		size int64
		mode fs.FileMode
	}{{-1, 0600}, {1, fs.ModeSymlink}, {1, fs.ModeDir}, {(1 << 40) + 1, 0600}} {
		if err := space.add(item.size, item.mode); err == nil {
			t.Fatal("unbounded or nonregular checkpoint file accepted")
		}
	}
	space.files = 70000
	if err := space.add(0, 0600); err == nil {
		t.Fatal("checkpoint exceeded the total member budget")
	}
	if _, err := space.needed((1 << 40) + 1); err == nil {
		t.Fatal("oversized database estimate overflowed or passed")
	}
}

func TestCheckpointPreflightHandlesOptionalPathsAndRefusesUnsafeOrInsufficientStorage(t *testing.T) {
	env, _ := installationDatabase(t, "sqlite", "")
	settings, err := config.LoadConfiguration(env)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"empty plugin paths", "missing plugin paths", "plugin path is a file", "plugin symlink", "snapshot symlink", "missing CA", "recursive plugin path", "missing database", "oversized database", "low capacity"} {
		t.Run(scenario, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.Chmod(directory, 0700); err != nil {
				t.Fatal(err)
			}
			success := false
			expected := ""
			switch scenario {
			case "empty plugin paths":
				t.Setenv("PIPED_PLUGIN_DIRECTORY", "")
				t.Setenv("PIPED_PLUGIN_DATA_DIRECTORY", "")
				success = true
			case "missing plugin paths":
				t.Setenv("PIPED_PLUGIN_DIRECTORY", filepath.Join(directory, "missing-packages"))
				t.Setenv("PIPED_PLUGIN_DATA_DIRECTORY", filepath.Join(directory, "missing-data"))
				success = true
			case "plugin path is a file":
				expected = "plugin files could not be inspected"
				filename := filepath.Join(directory, "file")
				if err := os.WriteFile(filename, nil, 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PIPED_PLUGIN_DIRECTORY", filename)
			case "plugin symlink":
				expected = "bounded regular plugin files"
				if err := os.Symlink(env, filepath.Join(directory, "outside")); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PIPED_PLUGIN_DIRECTORY", directory)
			case "snapshot symlink":
				expected = "bounded regular plugin files"
				target := filepath.Join(t.TempDir(), "snapshot.json")
				if err := os.WriteFile(target, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(directory, ".piped-plugins-v1.json")); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PIPED_DATA_DIRECTORY", directory)
				t.Setenv("PIPED_DATABASE_PATH", settings.DatabasePath)
			case "missing CA":
				expected = "could not read the configured CA"
				t.Setenv("PIPED_PLUGIN_CA_FILE", filepath.Join(directory, "missing.pem"))
			case "recursive plugin path":
				expected = "requires separate configuration"
				t.Setenv("PIPED_PLUGIN_DIRECTORY", settings.DataDirectory)
			case "missing database":
				expected = "database size could not be inspected"
				t.Setenv("PIPED_DATABASE_PATH", filepath.Join(directory, "missing.db"))
			case "oversized database":
				expected = "too large to estimate"
				filename := filepath.Join(directory, "oversized.db")
				file, err := os.OpenFile(filename, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				// Sparse metadata only: do not allocate a large payload or fill disk.
				if err := file.Truncate((1 << 40) + 1); err != nil {
					_ = file.Close()
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PIPED_DATABASE_PATH", filename)
			case "low capacity":
				t.Setenv("PIPED_MIN_FREE_DISK_MIB", "1048576")
			}
			err := PreflightUpgradeSpace(context.Background(), env)
			if success && err != nil || !success && err == nil {
				t.Fatal("preflight accepted unsafe metadata or rejected optional empty paths", scenario, err)
			}
			if scenario == "low capacity" && !errors.Is(err, capacity.ErrLimited) {
				t.Fatal("insufficient workspace did not preserve the capacity error", err)
			}
			if expected != "" && (err == nil || !strings.Contains(err.Error(), expected)) {
				t.Fatal("preflight fixture did not reach its intended metadata boundary", scenario, err)
			}
			if _, err := os.Stat(filepath.Join(directory, upgradeDirectory)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("preflight created recovery authority", err)
			}
		})
	}
}

type failedPreflightEntry struct{ fs.DirEntry }

func (failedPreflightEntry) Info() (fs.FileInfo, error) {
	return nil, errors.New("PRIVATE_FILE_METADATA_FAILURE")
}

func TestCheckpointPreflightUnavailableEntryCannotChangeTheEstimateOrDiscloseDetails(t *testing.T) {
	space := checkpointSpace{files: 3, bytes: 100}
	err := space.addEntry(failedPreflightEntry{})
	if err == nil || strings.Contains(err.Error(), "PRIVATE_") || space.files != 3 || space.bytes != 100 {
		t.Fatal("unavailable file metadata changed the estimate or exposed raw details", space, err)
	}
}

func TestCheckpointSpacePreflightIsReadOnlyAndCanRunWithTheApplicationDatabaseOpen(t *testing.T) {
	env, _ := installation(t)
	settings, err := config.LoadConfiguration(env)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenDatabase(context.Background(), upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	before, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := PreflightUpgradeSpace(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(env)
	if err != nil || string(before) != string(after) {
		t.Fatal("preflight changed the private configuration", err)
	}
	if _, err := os.Stat(filepath.Join(settings.DataDirectory, upgradeDirectory)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("read-only preflight created recovery authority", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := PreflightUpgradeSpace(ctx, env); !errors.Is(err, context.Canceled) {
		t.Fatal("preflight ignored cancellation", err)
	}
	if err := PreflightUpgradeSpace(context.Background(), filepath.Join(t.TempDir(), "missing.env")); err == nil {
		t.Fatal("missing installation passed preflight")
	}
	t.Setenv("PIPED_MIN_FREE_DISK_MIB", "0")
	t.Setenv("PIPED_DATABASE_PATH", filepath.Join(t.TempDir(), "missing.db"))
	if err := PreflightUpgradeSpace(context.Background(), env); err != nil {
		t.Fatal("explicit capacity opt-out was ignored", err)
	}
}
