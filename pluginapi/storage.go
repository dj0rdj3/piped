package pluginapi

import (
	"bytes"
	"io"
)

// FileInfo describes an ordinary file in the calling plugin's private storage.
type FileInfo struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// ReadSecret returns an explicitly declared, configured secret to this backend.
// Do not return it in action results, log it, or write it to file storage.
func ReadSecret(name string) ([]byte, error) {
	var value []byte
	err := Call("secrets.read", struct {
		Name string `json:"name"`
	}{name}, &value)
	return value, err
}

func ListFiles() ([]FileInfo, error) {
	var files []FileInfo
	err := Call("storage.list", struct{}{}, &files)
	return files, err
}

// ReadFile allocates the entire file. Use OpenFile or ReadFileTo for large files
// that would exceed the guest memory budget.
func ReadFile(name string) ([]byte, error) {
	file, err := OpenFile(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}

// WriteFile atomically replaces a file, bounded to 1 GiB. Names are flat ASCII
// filenames, at most 128 bytes, starting with a letter or digit; no paths or links.
func WriteFile(name string, data []byte) error {
	return WriteFileFrom(name, bytes.NewReader(data))
}

func DeleteFile(name string) error {
	return Call("storage.delete", struct {
		Name string `json:"name"`
	}{name}, nil)
}
