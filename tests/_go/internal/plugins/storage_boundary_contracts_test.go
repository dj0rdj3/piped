package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestStorageInventoryRejectsUnsafeEntriesAndExactQuotaOverflow(t *testing.T) {
	for _, scenario := range []string{"too many files", "oversized file", "total quota", "invalid name", "invalid staging", "insecure staging", "oversized staging"} {
		t.Run(scenario, func(t *testing.T) {
			directory := t.TempDir()
			root, err := os.OpenRoot(directory)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			write := func(name string, size int64, mode os.FileMode) {
				file, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR, mode)
				if err != nil {
					t.Fatal(err)
				}
				if err := file.Truncate(size); err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			}
			staging := false
			switch scenario {
			case "too many files":
				for i := 0; i < 258; i++ {
					write(fmt.Sprintf("file-%03d", i), 0, 0600)
				}
			case "oversized file":
				write("large", 1073741825, 0600)
			case "total quota":
				write("first", 1073741824, 0600)
				write("second", 1, 0600)
			case "invalid name":
				write("_invalid", 0, 0600)
			case "invalid staging":
				write(".piped-write-invalid", 0, 0600)
				staging = true
			case "insecure staging":
				write(".piped-write-0123456789abcdef0123456789abcdef", 0, 0644)
				staging = true
			case "oversized staging":
				write(".piped-write-0123456789abcdef0123456789abcdef", 1073741825, 0600)
				staging = true
			}
			if staging {
				if err := cleanInterruptedWrites(root); err == nil {
					t.Fatal("unsafe staging entry accepted")
				}
			} else {
				if _, _, err := storageFiles(root, ""); err == nil {
					t.Fatal("unsafe inventory accepted")
				}
			}
		})
	}
	t.Run("257 empty files", func(t *testing.T) {
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		for i := 0; i < 257; i++ {
			if err := root.WriteFile(fmt.Sprintf("f-%03d", i), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := storageFiles(root, ""); err == nil {
			t.Fatal("file count exceeded 256")
		}
	})
}

func TestStoragePermissionFailuresPreserveCommittedData(t *testing.T) {
	for _, operation := range []string{"read", "delete", "write", "cleanup"} {
		t.Run(operation, func(t *testing.T) {
			m, call, ctx, _ := streamFixture(t)
			root := call.entry.storage
			if err := root.WriteFile("state", []byte("committed"), 0600); err != nil {
				t.Fatal(err)
			}
			directory := filepath.Join(m.config.DataDirectory, "fixture")
			if operation == "read" {
				if err := root.Chmod("state", 0200); err != nil {
					t.Fatal(err)
				}
				defer root.Chmod("state", 0600)
			} else {
				if operation == "cleanup" {
					if err := root.WriteFile(".piped-write-0123456789abcdef0123456789abcdef", []byte("staged"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Chmod(directory, 0500); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(directory, 0700)
			}
			if operation == "cleanup" {
				if err := cleanInterruptedWrites(root); err == nil {
					t.Fatal("failed staging removal accepted")
				}
				return
			}
			if _, err := m.storageCall(ctx, call, "storage."+operation, json.RawMessage(`{"name":"state","data":"bmV3"}`)); err == nil {
				t.Fatal("filesystem failure reported success")
			}
			if operation == "read" {
				if err := root.Chmod("state", 0600); err != nil {
					t.Fatal(err)
				}
			}
			value, err := root.ReadFile("state")
			if err != nil || string(value) != "committed" {
				t.Fatal("failed storage operation changed committed file", err)
			}
		})
	}
}

func TestStorageInitializationRejectsUnavailableDirectories(t *testing.T) {
	t.Run("file parent", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "parent")
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if root, err := privateDirectory(filepath.Join(path, "child")); err == nil || root != nil {
			t.Fatal("non-directory parent accepted")
		}
	})
	for _, scenario := range []string{"base permissions", "cannot create plugin directory", "plugin is file", "cannot read plugin directory"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "data")
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			config := Config{DataDirectory: path}
			m := &Manager{config: config}
			e := &entry{Package: &Package{Manifest: storageManifest(), Enabled: true}}
			switch scenario {
			case "base permissions":
				if err := os.Chmod(path, 0755); err != nil {
					t.Fatal(err)
				}
			case "cannot create plugin directory":
				if err := os.Chmod(path, 0500); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(path, 0700)
			case "plugin is file":
				if err := os.WriteFile(filepath.Join(path, "fixture"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "cannot read plugin directory":
				if err := os.Mkdir(filepath.Join(path, "fixture"), 0000); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(filepath.Join(path, "fixture"), 0700)
			}
			err := m.openStorage(e)
			if e.storage != nil {
				defer e.storage.Close()
			}
			if err == nil {
				t.Fatal("unusable storage initialized")
			}
		})
	}
}

func TestStorageControlRejectsMalformedAndIncompatibleRequests(t *testing.T) {
	m, call, ctx, module := streamFixture(t)
	if err := call.entry.storage.WriteFile("large", make([]byte, 32769), 0600); err != nil {
		t.Fatal(err)
	}
	for _, request := range []struct{ method, input string }{
		{"storage.list", `{"unknown":true}`},
		{"storage.read", `{"name":"large"}`},
		{"storage.write", `{"name":"../escape","data":"bmV3"}`},
		{"storage.open-read", `{"name":false}`},
		{"storage.close-read", `{"handle":"invalid"}`},
		{"storage.unknown", `{"name":"state"}`},
	} {
		if _, err := m.storageCall(ctx, call, request.method, json.RawMessage(request.input)); err == nil {
			t.Fatal("invalid storage request accepted", request)
		}
	}
	if err := call.closeStream(999); err == nil {
		t.Fatal("unknown capability closed successfully")
	}
	if m.fileIO(context.Background(), module, 1, 999, 0, 1) != -1 {
		t.Fatal("file I/O without invocation accepted")
	}
	handle := streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
	for _, method := range []string{"storage.write", "storage.delete"} {
		if _, err := m.storageCall(ctx, call, method, json.RawMessage(`{"name":"large"}`)); err == nil {
			t.Fatal("inline mutation bypassed active staging serialization", method)
		}
	}
	if err := call.streams[handle].file.Close(); err != nil {
		t.Fatal(err)
	}
	if m.fileIO(ctx, module, 2, handle, 0, 1) != -1 || !call.streams[handle].failed {
		t.Fatal("closed file write reported success or remained committable")
	}
}

func TestAbandonedStreamReportsCleanupFailure(t *testing.T) {
	m, call, ctx, _ := streamFixture(t)
	handle := streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
	temporary := call.streams[handle].temporary
	path := filepath.Join(m.config.DataDirectory, "fixture")
	if err := os.Chmod(path, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0700)
	if err := call.closeStream(handle); err == nil {
		t.Fatal("failed cleanup reported success")
	}
	if len(call.streams) != 0 || call.staging != nil {
		t.Fatal("cleanup failure retained an active capability")
	}
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := call.entry.storage.Remove(temporary); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestInlineStorageWriteCannotExceedRemainingQuota(t *testing.T) {
	manager, call, ctx, _ := streamFixture(t)
	file, err := call.entry.storage.OpenFile("quota", os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(1073741824); err != nil {
		t.Fatal(err)
	}
	file.Close()
	if _, err := manager.storageCall(ctx, call, "storage.write", json.RawMessage(`{"name":"new-state","data":"eA=="}`)); err == nil {
		t.Fatal("inline write exceeded remaining byte budget")
	}
	names, err := storageNames(call.entry.storage)
	if err != nil || len(names) != 1 || names[0] != "quota" {
		t.Fatal("failed inline write left partial file", names, err)
	}
}

func TestStorageHelpersRejectMissingRootsMalformedRequestsAndClosedCleanup(t *testing.T) {
	manager, call, ctx, _ := streamFixture(t)
	root := call.entry.storage
	call.entry.storage = nil
	if _, err := manager.storageCall(ctx, call, "storage.read", json.RawMessage(`{"name":"state"}`)); err == nil {
		t.Fatal("missing storage root accepted")
	}
	call.entry.storage = root
	if _, err := manager.storageCall(ctx, call, "storage.read", json.RawMessage(`{"name":false}`)); err == nil {
		t.Fatal("malformed inline request accepted")
	}
	root.Close()
	if err := cleanInterruptedWrites(root); err == nil {
		t.Fatal("unavailable cleanup reported success")
	}
}

func TestStreamCapabilitiesRejectWrongKindAndConcurrentWriters(t *testing.T) {
	m, call, ctx, _ := streamFixture(t)
	if err := call.entry.storage.WriteFile("state", []byte("committed"), 0600); err != nil {
		t.Fatal(err)
	}
	reader := streamControl(t, m, call, ctx, "storage.open-read", map[string]string{"name": "state"})
	writer := streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
	for _, request := range []struct {
		method string
		handle uint32
	}{
		{"storage.close-read", 999}, {"storage.commit-write", reader}, {"storage.close-read", writer},
	} {
		data, err := json.Marshal(map[string]uint32{"handle": request.handle})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.storageCall(ctx, call, request.method, data); err == nil {
			t.Fatal("wrong capability accepted", request)
		}
	}
	for _, method := range []string{"storage.open-read", "storage.open-write"} {
		if _, err := m.storageCall(ctx, call, method, json.RawMessage(`{"name":"state"}`)); err == nil {
			t.Fatal("third stream accepted", method)
		}
	}
	if err := call.closeStream(reader); err != nil {
		t.Fatal(err)
	}
	if _, err := m.storageCall(ctx, call, "storage.open-write", json.RawMessage(`{"name":"other"}`)); err == nil {
		t.Fatal("concurrent staged writer accepted")
	}
	if len(call.streams) != 1 || call.staging != call.streams[writer] {
		t.Fatal("rejected controls revoked another capability")
	}
}

func TestStreamCommitRechecksExternalQuotaChanges(t *testing.T) {
	for _, scenario := range []string{"file count", "byte count"} {
		t.Run(scenario, func(t *testing.T) {
			m, call, ctx, _ := streamFixture(t)
			handle := streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "new-state"})
			stream := call.streams[handle]
			if n, err := stream.file.Write([]byte("x")); n != 1 || err != nil {
				t.Fatal("staging fixture", n, err)
			}
			stream.position = 1
			if scenario == "file count" {
				for i := 0; i < 256; i++ {
					if err := call.entry.storage.WriteFile(fmt.Sprintf("other-%03d", i), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				file, err := call.entry.storage.OpenFile("other", os.O_CREATE|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				if err := file.Truncate(1073741824); err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			}
			data, err := json.Marshal(map[string]uint32{"handle": handle})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.storageCall(ctx, call, "storage.commit-write", data); err == nil {
				t.Fatal("stale quota allowed commit")
			}
			if _, err := call.entry.storage.Stat("new-state"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("rejected commit published file", err)
			}
			if len(call.streams) != 0 || call.staging != nil {
				t.Fatal("rejected commit retained writer")
			}
		})
	}
}

func TestControlCallBudgetCannotBeBypassedWithAnotherMethod(t *testing.T) {
	m, call, ctx, module := streamFixture(t)
	request := []byte(`{"method":"storage.list","input":{}}`)
	if !module.Memory().Write(0, request) {
		t.Fatal("request fixture")
	}
	for i := 0; i < 32; i++ {
		if m.hostCall(ctx, module, 0, uint32(len(request)), 4096, 4096) == 0 {
			t.Fatal("valid control call rejected before budget", i)
		}
	}
	if m.hostCall(ctx, module, 0, uint32(len(request)), 4096, 4096) != 0 {
		t.Fatal("33rd control call accepted")
	}
	if len(call.streams) != 0 {
		t.Fatal("exhausted control request created capability")
	}
}
