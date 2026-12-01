package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

var errConfigurationIO = errors.New("fixture configuration I/O failure")

type configurationFaults struct {
	configurationOS
	phase           string
	closed, removed int
	replacement     os.FileInfo
}

func (f *configurationFaults) Lstat(path string) (os.FileInfo, error) {
	if f.phase == "lstat" {
		return nil, errConfigurationIO
	}
	return f.configurationOS.Lstat(path)
}
func (f *configurationFaults) Open(path string) (configurationReader, error) {
	if f.phase == "open" {
		return nil, errConfigurationIO
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return &configurationReadFault{File: file, fault: f}, nil
}
func (f *configurationFaults) CreatePrivate(path string) (configurationWriter, error) {
	file, err := f.configurationOS.CreatePrivate(path)
	if err != nil {
		return nil, err
	}
	return &configurationWriteFault{configurationWriter: file, fault: f}, nil
}
func (f *configurationFaults) Remove(path string) error {
	f.removed++
	return f.configurationOS.Remove(path)
}

type configurationReadFault struct {
	*os.File
	fault *configurationFaults
}

func (f *configurationReadFault) Stat() (os.FileInfo, error) {
	if f.fault.phase == "stat" {
		return nil, errConfigurationIO
	}
	if f.fault.phase == "replacement" {
		return f.fault.replacement, nil
	}
	if f.fault.phase == "permissions" {
		if err := f.File.Chmod(0644); err != nil {
			return nil, err
		}
	}
	return f.File.Stat()
}
func (f *configurationReadFault) Read(data []byte) (int, error) {
	if f.fault.phase == "read" {
		return 0, errConfigurationIO
	}
	return f.File.Read(data)
}
func (f *configurationReadFault) Close() error { f.fault.closed++; return f.File.Close() }

type configurationWriteFault struct {
	configurationWriter
	fault *configurationFaults
}

func (f *configurationWriteFault) Write(data []byte) (int, error) {
	if f.fault.phase == "write" {
		n, err := f.configurationWriter.Write(data[:len(data)/2])
		if err != nil {
			return n, err
		}
		return n, errConfigurationIO
	}
	return f.configurationWriter.Write(data)
}
func (f *configurationWriteFault) Sync() error {
	if f.fault.phase == "sync" {
		return errConfigurationIO
	}
	return f.configurationWriter.Sync()
}
func (f *configurationWriteFault) Close() error {
	f.fault.closed++
	err := f.configurationWriter.Close()
	if f.fault.phase == "close" && f.fault.closed == 1 {
		return errConfigurationIO
	}
	return err
}

func TestConfigurationReadFailuresAndReplacementCannotReleaseADeploymentKey(t *testing.T) {
	for _, phase := range []string{"lstat", "open", "stat", "replacement", "permissions", "read", "success"} {
		t.Run(phase, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".env")
			if err := GenerateEnv(path); err != nil {
				t.Fatal(err)
			}
			other := filepath.Join(t.TempDir(), "other.env")
			if err := GenerateEnv(other); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(other)
			if err != nil {
				t.Fatal(err)
			}
			fault := &configurationFaults{phase: phase, replacement: info}
			config, err := loadSettings(path, fault)
			if phase == "success" {
				if err != nil || config == nil || config.Vault == nil {
					t.Fatal("valid private configuration rejected", err)
				}
			} else if err == nil || config != nil {
				t.Fatal("failed or replaced configuration released usable settings", phase, err)
			}
			expected := 1
			if phase == "lstat" || phase == "open" {
				expected = 0
			}
			if fault.closed != expected {
				t.Fatal("failed settings read leaked an open file", fault.closed)
			}
		})
	}
}

func TestFailedConfigurationWritesRemoveIncompleteFilesAndAllowFreshRetry(t *testing.T) {
	for _, phase := range []string{"write", "sync", "close"} {
		t.Run(phase, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".env")
			fault := &configurationFaults{phase: phase}
			if err := generateEnv(path, fault); !errors.Is(err, errConfigurationIO) {
				t.Fatal("configuration write failure was swallowed", phase, err)
			}
			if fault.removed != 1 || fault.closed < 1 {
				t.Fatal("failed configuration creation did not close and remove partial file", fault.removed, fault.closed)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("incomplete key configuration remained usable", err)
			}
			if err := GenerateEnv(path); err != nil {
				t.Fatal("fresh configuration retry failed", err)
			}
			config, err := LoadConfiguration(path)
			if err != nil || config.Vault == nil {
				t.Fatal("fresh retry did not produce a usable deployment key", err)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			info, err := file.Stat()
			file.Close()
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("retry weakened private file permissions", err)
			}
		})
	}
}
