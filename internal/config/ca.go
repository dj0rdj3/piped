package config

import (
	"crypto/x509"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// ReadPluginCAFile freezes validated operator-selected trust material. Runtime
// clients and encrypted exports must accept the same files and bytes.
func ReadPluginCAFile(filename string) ([]byte, error) {
	if !filepath.IsAbs(filename) {
		return nil, errors.New("PIPED_PLUGIN_CA_FILE must be an absolute path")
	}
	before, err := os.Lstat(filename)
	if err != nil {
		return nil, errors.New("plugin CA file could not be read")
	}
	if !before.Mode().IsRegular() || before.Mode().Perm()&0022 != 0 || before.Size() > 1024*1024 {
		return nil, errors.New("plugin CA file must be a regular file, at most 1 MiB, without group or other write access")
	}
	file, err := os.Open(filename) // #nosec G304 -- Operator-selected absolute file; bounded reads, stable inode and write permissions are checked.
	if err != nil {
		return nil, errors.New("plugin CA file could not be opened")
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, after) || after.Mode().Perm()&0022 != 0 {
		return nil, errors.New("plugin CA file changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 1024*1024+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 1024*1024 {
		return nil, errors.New("plugin CA file exceeds 1 MiB")
	}
	if !x509.NewCertPool().AppendCertsFromPEM(data) {
		return nil, errors.New("plugin CA file contains no valid PEM certificates")
	}
	return data, nil
}
