package recovery

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
)

// Files are synced when extracted. Sync directory entries once, bottom-up,
// before publication so nested plugin files also survive a power loss. Reading
// one directory at a time avoids retaining the complete installation tree.
func syncRestoreDirectories(ctx context.Context, directory string) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	return syncRestoreDirectory(ctx, root, ".")
}

func syncRestoreDirectory(ctx context.Context, root *os.Root, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := fs.ReadDir(root.FS(), name)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if err := syncRestoreDirectory(ctx, root, path.Join(name, entry.Name())); err != nil {
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := root.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}
