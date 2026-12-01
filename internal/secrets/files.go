package secrets

import (
	"io"
	"os"
)

// Configuration I/O is kept at the trust boundary so changed files and failed
// writes can be tested independently of the settings parser and vault.
type configurationReader interface {
	io.ReadCloser
	Stat() (os.FileInfo, error)
}
type configurationWriter interface {
	io.WriteCloser
	Sync() error
}
type configurationFiles interface {
	Lstat(string) (os.FileInfo, error)
	Open(string) (configurationReader, error)
	CreatePrivate(string) (configurationWriter, error)
	Remove(string) error
}
type configurationOS struct{}

func (configurationOS) Lstat(path string) (os.FileInfo, error)        { return os.Lstat(path) }
func (configurationOS) Open(path string) (configurationReader, error) { return os.Open(path) }
func (configurationOS) CreatePrivate(path string) (configurationWriter, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
}
func (configurationOS) Remove(path string) error { return os.Remove(path) }
