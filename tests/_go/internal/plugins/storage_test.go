package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"piped/internal/store"
)

func storageManifest() Manifest {
	m := manifest()
	m.Actions = append(m.Actions, "files")
	m.Capabilities = []string{"storage:read", "storage:write"}
	return m
}

func fileAction(t *testing.T, m *Manager, operation, name string, data []byte, denied bool) Result {
	t.Helper()
	input, _ := json.Marshal(map[string]any{"operation": operation, "name": name, "data": data})
	result, err := m.Invoke(context.Background(), store.Actor{}, "fixture", "files", input)
	if err != nil || string(result.Data["denied"]) != fmt.Sprint(denied) {
		t.Fatalf("%s %q: %+v %v", operation, name, result, err)
	}
	return result
}

func TestStorageSDKPersistsAndConfinesFiles(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "data")
	m := fixtureManager(t, storageManifest(), guest(t), Config{DataDirectory: directory})
	payload := []byte{0, 1, 2, 255}
	fileAction(t, m, "write", "state.bin", payload, false)
	for _, name := range []string{"../other/state.bin", "/etc/passwd", ".env", "one/two", "..", "a\\b", strings.Repeat("x", 129)} {
		fileAction(t, m, "read", name, nil, true)
		fileAction(t, m, "write", name, []byte("attack"), true)
		fileAction(t, m, "delete", name, nil, true)
	}
	m.Close()
	m = fixtureManager(t, storageManifest(), guest(t), Config{DataDirectory: directory})
	result := fileAction(t, m, "read", "state.bin", nil, false)
	var read []byte
	if json.Unmarshal(result.Data["value"], &read) != nil || !bytes.Equal(read, payload) {
		t.Fatal("persistent binary data changed")
	}
	fileAction(t, m, "write", "state.bin", []byte("replacement"), false)
	fileAction(t, m, "list", "", nil, false)
	info, err := os.Stat(filepath.Join(directory, "fixture", "state.bin"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("file privacy: %v", err)
	}
	fileAction(t, m, "delete", "state.bin", nil, false)
	fileAction(t, m, "read", "state.bin", nil, true)
}

func TestStorageDeniesLinksAndSpecialFiles(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "fifo", "directory"} {
		t.Run(kind, func(t *testing.T) {
			directory := filepath.Join(t.TempDir(), "data")
			m := fixtureManager(t, storageManifest(), guest(t), Config{DataDirectory: directory})
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(outside, []byte("outside-private"), 0600); err != nil {
				t.Fatal(err)
			}
			name := filepath.Join(directory, "fixture", "escape")
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(outside, name)
			case "hardlink":
				err = os.Link(outside, name)
			case "fifo":
				err = syscall.Mkfifo(name, 0600)
			case "directory":
				err = os.Mkdir(name, 0700)
			}
			if err != nil {
				t.Fatal(err)
			}
			fileAction(t, m, "read", "escape", nil, true)
			fileAction(t, m, "write", "escape", []byte("changed"), true)
			fileAction(t, m, "delete", "escape", nil, true)
			value, err := os.ReadFile(outside)
			if err != nil || string(value) != "outside-private" {
				t.Fatal("outside file changed")
			}
		})
	}
}

func TestStorageQuotaAndAtomicReplacement(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "data")
	m := fixtureManager(t, storageManifest(), guest(t), Config{DataDirectory: directory})
	root := m.entries[0].storage
	file, err := root.OpenFile("limit", os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate((1024 * 1024 * 1024)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	files, total, err := storageFiles(root, "")
	if err != nil || total != 1024*1024*1024 || len(files) != 1 {
		t.Fatalf("one file should use full quota: %v %d %v", files, total, err)
	}
	fileAction(t, m, "write", "overflow", []byte{1}, true)
	fileAction(t, m, "write", "empty", nil, false)
	for i := 2; i < 256; i++ {
		if err := root.WriteFile(fmt.Sprint("file", i), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	fileAction(t, m, "write", "extra", nil, true)
	fileAction(t, m, "write", "empty", nil, false)
	// Replacing a full-quota file discounts its old size rather than double-counting.
	fileAction(t, m, "write", "limit", []byte("replacement"), false)
	result := fileAction(t, m, "read", "limit", nil, false)
	var data []byte
	_ = json.Unmarshal(result.Data["value"], &data)
	if string(data) != "replacement" {
		t.Fatal("replacement did not preserve contents")
	}
	if err := root.Remove("file2"); err != nil {
		t.Fatal(err)
	}
	oversized, err := root.OpenFile("oversized", os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := oversized.Truncate((1024 * 1024 * 1024) + 1); err != nil {
		t.Fatal(err)
	}
	_ = oversized.Close()
	if _, _, err := storageFiles(root, ""); err == nil {
		t.Fatal("file larger than 1 GiB accepted")
	}
}

func TestStorageRequiresCapabilityAndFreshAuthority(t *testing.T) {
	for _, grant := range []bool{false, true} {
		for _, authorized := range []bool{false, true} {
			mft := storageManifest()
			if !grant {
				mft.Capabilities = nil
			}
			checks := 0
			m := fixtureManager(t, mft, guest(t), Config{DataDirectory: filepath.Join(t.TempDir(), "data"), Authorize: func(context.Context, store.Actor, string) error {
				checks++
				if !authorized && checks > 1 {
					return store.ErrForbidden
				}
				return nil
			}})
			result, err := m.Invoke(context.Background(), store.Actor{}, "fixture", "files", json.RawMessage(`{"operation":"write","name":"state","data":"eA=="}`))
			if !authorized {
				if err == nil {
					t.Fatal("revoked result returned")
				}
				continue
			}
			if err != nil || string(result.Data["denied"]) != fmt.Sprint(!grant) {
				t.Fatalf("grant=%v: %+v %v", grant, result, err)
			}
		}
	}
}

func TestStorageRecoversInterruptedReplacement(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "data")
	m := fixtureManager(t, storageManifest(), guest(t), Config{DataDirectory: directory})
	fileAction(t, m, "write", "state", []byte("committed"), false)
	if err := m.entries[0].storage.WriteFile(".piped-write-"+strings.Repeat("a", 32), []byte("interrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	m.Close()
	m = fixtureManager(t, storageManifest(), guest(t), Config{DataDirectory: directory})
	fileAction(t, m, "read", "state", nil, false)
	files, err := os.ReadDir(filepath.Join(directory, "fixture"))
	if err != nil || len(files) != 1 {
		t.Fatalf("temporary write retained: %v", err)
	}
}

func TestStorageReadAndWriteGrantsAreSeparate(t *testing.T) {
	for _, capability := range []string{"storage:read", "storage:write"} {
		mft := storageManifest()
		mft.Capabilities = []string{capability}
		m := fixtureManager(t, mft, guest(t), Config{DataDirectory: filepath.Join(t.TempDir(), "data")})
		if err := m.entries[0].storage.WriteFile("seed", []byte("public state"), 0600); err != nil {
			t.Fatal(err)
		}
		fileAction(t, m, "read", "seed", nil, capability != "storage:read")
		fileAction(t, m, "list", "", nil, capability != "storage:read")
		fileAction(t, m, "write", "new", []byte("state"), capability != "storage:write")
		fileAction(t, m, "delete", "seed", nil, capability != "storage:write")
	}
}

func TestStorageSerializesActionsBeforeQuotaChecks(t *testing.T) {
	mft := storageManifest()
	mft.Capabilities = append(mft.Capabilities, "hosts:read")
	entered := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := fixtureManager(t, mft, guest(t), Config{DataDirectory: filepath.Join(t.TempDir(), "data"), Dispatch: func(ctx context.Context, _ store.Actor, _ string, _ json.RawMessage) (any, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = m.Invoke(ctx, store.Actor{}, "fixture", "hosts", json.RawMessage(`{}`))
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("guest did not enter host operation")
	}
	if _, err := m.Invoke(context.Background(), store.Actor{}, "fixture", "files", json.RawMessage(`{"operation":"write","name":"race","data":"eA=="}`)); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("concurrent storage action admitted: %v", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancel did not join storage action")
	}
	fileAction(t, m, "read", "race", nil, true)
}

func TestStorageStartupRejectsMissingConfigurationAndLinkedRoots(t *testing.T) {
	for _, kind := range []string{"missing", "root-symlink", "plugin-symlink", "public-root"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "data")
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.Mkdir(outside, 0700); err != nil {
				t.Fatal(err)
			}
			if kind == "missing" {
				path = ""
			} else if kind == "root-symlink" {
				if err := os.Symlink(outside, path); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if kind == "public-root" {
					if err := os.Chmod(path, 0755); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "plugin-symlink" {
					if err := os.Symlink(outside, filepath.Join(path, "fixture")); err != nil {
						t.Fatal(err)
					}
				}
			}
			m := &Manager{config: Config{DataDirectory: path}}
			e := &entry{Package: &Package{Enabled: true, Manifest: storageManifest()}}
			if err := m.openStorage(e); err == nil {
				_ = e.storage.Close()
				t.Fatal("unsafe or missing storage root accepted")
			}
		})
	}
}
