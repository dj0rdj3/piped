package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

// SchemaFingerprint fences unattended updates from migrations that would make
// restoring the previous executable unsafe. It includes every database family.
func SchemaFingerprint() (string, error) { return schemaFingerprint(migrations) }

func schemaFingerprint(files fs.FS) (string, error) {
	var paths []string
	err := fs.WalkDir(files, "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(path, ".sql") {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", errors.New("missing release migrations")
	}
	hash := sha256.New()
	for _, path := range paths {
		data, err := fs.ReadFile(files, path)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(hash, "%s\x00%d\x00", path, len(data))
		hash.Write(data)
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}
