package recovery

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"

	"golang.org/x/sys/unix"
	"piped/internal/capacity"
)

// Reconcile files within the existing directories rather than renaming their
// roots: a plugin directory may itself be a Docker bind mount. This is repeatable
// after interruption and avoids rewriting files whose bytes already match.
func restoreUpgradeDirectory(ctx context.Context, source, destination string, private bool) error {
	if destination == "" {
		return nil
	}
	if err := os.MkdirAll(destination, 0700); err != nil {
		return err
	}
	target, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer target.Close()
	var archived fs.FS
	root, err := os.OpenRoot(source)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if root != nil {
		defer root.Close()
		archived = root.FS()
	}
	// Validate the target before modifying it. Links and special files are never
	// followed or overwritten as a side effect of recovery.
	if err := validateUpgradeDirectory(ctx, target.FS()); err != nil {
		return err
	}
	if private {
		if err := fs.WalkDir(target.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !entry.IsDir() {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode().Perm() != 0700 {
				return target.Chmod(name, 0700)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if root != nil {
		if err := fs.WalkDir(archived, ".", func(name string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if entry.IsDir() {
				return target.MkdirAll(name, 0700)
			}
			return copyUpgradeFile(ctx, root, name, target, name, destination, private)
		}); err != nil {
			return err
		}
	}
	if err := fs.WalkDir(target.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if archived != nil {
			if _, err := fs.Stat(archived, name); err == nil {
				return nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return target.Remove(name)
	}); err != nil {
		return err
	}
	return syncRestoreDirectories(ctx, destination)
}

func validateUpgradeDirectory(ctx context.Context, files fs.FS) error {
	count := 0
	return fs.WalkDir(files, ".", func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		count++
		if count > maxRecoveryFiles || !entry.IsDir() && !entry.Type().IsRegular() {
			return errors.New("update recovery requires bounded directories without links or special files")
		}
		return nil
	})
}

func copyUpgradeFile(ctx context.Context, source *os.Root, sourceName string, destination *os.Root, destinationName, volume string, private bool) error {
	input, err := source.OpenFile(sourceName, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("update recovery source must be a regular file")
	}
	current, err := destination.OpenFile(destinationName, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err == nil {
		equal, compareErr := equalUpgradeFiles(input, current)
		if compareErr == nil && equal && private {
			compareErr = privatizeUpgradeFile(current)
		}
		if err := errors.Join(compareErr, current.Close()); err != nil {
			return err
		}
		if equal {
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := destination.MkdirAll(path.Dir(destinationName), 0700); err != nil {
		return err
	}
	temporary := path.Join(path.Dir(destinationName), ".restore-"+upgradeRandom())
	output, err := destination.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer destination.Remove(temporary)
	defer output.Close()
	_, copyErr := io.Copy(&capacity.Writer{Context: ctx, Directory: volume, Output: output}, input)
	if err := errors.Join(copyErr, output.Sync(), output.Close()); err != nil {
		return err
	}
	return destination.Rename(temporary, destinationName)
}

func privatizeUpgradeFile(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0600 {
		if err := file.Chmod(0600); err != nil {
			return err
		}
		return file.Sync()
	}
	return nil
}

func equalUpgradeFiles(source, target *os.File) (bool, error) {
	left, err := source.Stat()
	if err != nil {
		return false, err
	}
	right, err := target.Stat()
	if err != nil {
		return false, err
	}
	if !left.Mode().IsRegular() || !right.Mode().IsRegular() {
		return false, errors.New("update recovery requires regular files")
	}
	if left.Size() != right.Size() {
		return false, nil
	}
	leftHash, rightHash := sha256.New(), sha256.New()
	if _, err := io.Copy(leftHash, source); err != nil {
		return false, err
	}
	if _, err := io.Copy(rightHash, target); err != nil {
		return false, err
	}
	return string(leftHash.Sum(nil)) == string(rightHash.Sum(nil)), nil
}

func restoreUpgradeSingleFile(ctx context.Context, stage, name, destination string) error {
	source, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := os.OpenRoot(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer target.Close()
	if err := copyUpgradeFile(ctx, source, name, target, filepath.Base(destination), filepath.Dir(destination), false); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(destination))
}
