package plugins

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/tetratelabs/wazero/api"
	"piped/internal/store"
)

func streamFixture(t *testing.T) (*Manager, *invocation, context.Context, api.Module) {
	t.Helper()
	m := fixtureManager(t, storageManifest(), guest(t), Config{DataDirectory: filepath.Join(t.TempDir(), "data")})
	call := &invocation{entry: m.entries[0]}
	t.Cleanup(call.closeStreams)
	ctx := context.WithValue(context.Background(), invocationKey{}, call)
	exports := append([]byte{1}, wasmName("memory")...)
	exports = append(exports, 2, 0)
	module, err := m.runtime.Instantiate(ctx, wasmModule(section(5, []byte{1, 1, 32, 32}), section(7, exports)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = module.Close(context.Background()) })
	return m, call, ctx, module
}

func streamControl(t *testing.T, m *Manager, call *invocation, ctx context.Context, method string, input any) uint32 {
	t.Helper()
	encoded, _ := json.Marshal(input)
	result, err := m.storageCall(ctx, call, method, encoded)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	if opened, ok := result.(fileHandle); ok {
		return opened.Handle
	}
	return 0
}

func TestConnectionModeDeniesEvenAnExistingStreamingHandle(t *testing.T) {
	m, call, ctx, module := streamFixture(t)
	handle := streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
	if !module.Memory().Write(0, []byte("draft")) {
		t.Fatal("memory write")
	}
	call.connectionTest = true
	if count := m.fileIO(ctx, module, 2, handle, 0, 5); count != -1 {
		t.Fatal("connection mode wrote streaming data", count)
	}
	info, err := call.streams[handle].file.Stat()
	if err != nil || info.Size() != 0 {
		t.Fatal("denied write changed file", info, err)
	}
	call.connectionTest = false
	if count := m.fileIO(ctx, module, 2, handle, 0, 5); count != 5 {
		t.Fatal("positive streaming control failed", count)
	}
}

func TestPreviewStreamingAllowsReadsAndDeniesWrites(t *testing.T) {
	m, call, ctx, module := streamFixture(t)
	writer := streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
	if !module.Memory().Write(0, []byte("draft")) {
		t.Fatal("memory write")
	}
	call.preview = true
	if count := m.fileIO(ctx, module, 2, writer, 0, 5); count != -1 {
		t.Fatal("preview wrote streaming data", count)
	}
	if err := call.entry.storage.WriteFile("public", []byte("public"), 0600); err != nil {
		t.Fatal(err)
	}
	reader := streamControl(t, m, call, ctx, "storage.open-read", map[string]string{"name": "public"})
	if count := m.fileIO(ctx, module, 1, reader, 0, 6); count != 6 {
		t.Fatal("preview lost read-only streaming", count)
	}
	value, ok := module.Memory().Read(0, 6)
	if !ok || string(value) != "public" {
		t.Fatal("preview read changed data")
	}
}

func TestOneGiBFileStreamsThroughSDK(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "data")
	if parent := os.Getenv("PIPED_TEST_FILE_STREAM_DIRECTORY"); parent != "" {
		root, err := os.MkdirTemp(parent, "piped-file-stream-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(root); err != nil {
				t.Error(err)
			}
		})
		directory = filepath.Join(root, "data")
	}
	m := fixtureManager(t, storageManifest(), guest(t), Config{DataDirectory: directory})
	input, _ := json.Marshal(map[string]any{"operation": "stream-write", "name": "whole-quota.bin", "size": int64((1024 * 1024 * 1024))})
	result, err := m.Invoke(context.Background(), store.Actor{}, "fixture", "files", input)
	if err != nil || string(result.Data["denied"]) != "false" {
		t.Fatalf("full-quota SDK write: %+v %v", result, err)
	}
	file, err := os.Open(filepath.Join(directory, "fixture", "whole-quota.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() != 1024*1024*1024 {
		t.Fatalf("full-quota size: %v %v", info, err)
	}
	for _, offset := range []int64{0, 512 * 1024 * 1024, (1024 * 1024 * 1024) - 1024*1024} {
		data := make([]byte, 1024*1024)
		if _, err := file.ReadAt(data, offset); err != nil {
			t.Fatal(err)
		}
		if data[0] != 0xa5 || data[len(data)-1] != 0x5a {
			t.Fatal("stream data changed")
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	// A full-quota replacement may use the entire quota again.
	result, err = m.Invoke(context.Background(), store.Actor{}, "fixture", "files", input)
	if err != nil || string(result.Data["denied"]) != "false" {
		t.Fatalf("full-quota replacement: %+v %v", result, err)
	}
	input, _ = json.Marshal(map[string]any{"operation": "stream-read", "name": "whole-quota.bin"})
	result, err = m.Invoke(context.Background(), store.Actor{}, "fixture", "files", input)
	if err != nil || string(result.Data["denied"]) != "false" || string(result.Data["bytes"]) != "1073741824" {
		t.Fatalf("full-quota SDK read: %+v %v", result, err)
	}
	fileAction(t, m, "write", "overflow", []byte{1}, true)
}

func TestStreamFailureAndAbandonmentPreserveCommittedFile(t *testing.T) {
	m, call, ctx, module := streamFixture(t)
	if err := call.entry.storage.WriteFile("state", []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	handle := streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
	if !module.Memory().Write(0, []byte("replacement")) {
		t.Fatal("memory write")
	}
	if count := m.fileIO(ctx, module, 2, handle, 0, 11); count != 11 {
		t.Fatalf("write: %d", count)
	}
	// Simulate the final chunk reaching the exact quota without allocating a GiB.
	call.streams[handle].position = (1024 * 1024 * 1024)
	if count := m.fileIO(ctx, module, 2, handle, 0, 1); count != -1 {
		t.Fatal("over-quota chunk accepted")
	}
	encoded, _ := json.Marshal(map[string]uint32{"handle": handle})
	if _, err := m.storageCall(ctx, call, "storage.commit-write", encoded); err == nil {
		t.Fatal("failed stream committed")
	}
	value, err := call.entry.storage.ReadFile("state")
	if err != nil || string(value) != "original" {
		t.Fatal("failed write replaced original")
	}
	fileAction(t, m, "abort-write", "state", nil, false)
	value, err = call.entry.storage.ReadFile("state")
	if err != nil || string(value) != "original" {
		t.Fatal("abandoned write replaced original")
	}
	entries, err := os.ReadDir(filepath.Join(m.config.DataDirectory, "fixture"))
	if err != nil || len(entries) != 1 {
		t.Fatal("abandoned staging file leaked")
	}
}

func TestFileIORejectsBadMemoryHandlesBudgetsAndRevocation(t *testing.T) {
	m, call, ctx, module := streamFixture(t)
	handle := streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
	for _, test := range []struct {
		operation, pointer, length uint32
		badHandle                  bool
	}{
		{2, 0, (1024 * 1024) + 1, false},
		{2, module.Memory().Size() - 1, 2, false},
		{2, 0, 1, true},
		{1, 0, 1, false},
		{3, 0, 1, false},
	} {
		requestedHandle := handle
		if test.badHandle {
			requestedHandle++
		}
		if m.fileIO(ctx, module, test.operation, requestedHandle, test.pointer, test.length) != -1 {
			t.Fatal("invalid binary request accepted")
		}
		if call.streams[handle].position != 0 {
			t.Fatal("invalid binary request mutated stream")
		}
		streamControl(t, m, call, ctx, "storage.abort-write", map[string]uint32{"handle": handle})
		handle = streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
	}
	call.fileCalls = 65568
	if result := m.fileIO(ctx, module, 2, handle, 0, 1); result != -1 {
		t.Fatal("binary call budget bypassed")
	}
	streamControl(t, m, call, ctx, "storage.abort-write", map[string]uint32{"handle": handle})
	handle = streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
	call.fileCalls = 0
	call.fileBytes = (2 * 1024 * 1024 * 1024)
	if result := m.fileIO(ctx, module, 2, handle, 0, 1); result != -1 {
		t.Fatal("binary byte budget bypassed")
	}
	streamControl(t, m, call, ctx, "storage.abort-write", map[string]uint32{"handle": handle})
	handle = streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
	call.fileBytes = 0
	m.config.Authorize = func(context.Context, store.Actor, string) error { return store.ErrForbidden }
	if result := m.fileIO(ctx, module, 2, handle, 0, 1); result != -1 {
		t.Fatal("revoked writer remained authorized")
	}
	if call.streams[handle].position != 0 {
		t.Fatal("revoked write changed data")
	}
}

func TestFailedRawWriteCannotPublishPartialReplacement(t *testing.T) {
	for _, failure := range []string{"memory", "chunk", "calls", "authority", "grant"} {
		t.Run(failure, func(t *testing.T) {
			m, call, ctx, module := streamFixture(t)
			if err := call.entry.storage.WriteFile("state", []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			handle := streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
			if !module.Memory().Write(0, []byte("partial")) || m.fileIO(ctx, module, 2, handle, 0, 7) != 7 {
				t.Fatal("stage prefix")
			}
			pointer, length := uint32(0), uint32(1)
			authorize := m.config.Authorize
			capabilities := call.entry.Manifest.Capabilities
			switch failure {
			case "memory":
				pointer, length = module.Memory().Size()-1, 2
			case "chunk":
				length = (1024 * 1024) + 1
			case "calls":
				call.fileCalls = 65568
			case "authority":
				m.config.Authorize = func(context.Context, store.Actor, string) error { return store.ErrForbidden }
			case "grant":
				call.entry.Manifest.Capabilities = []string{"storage:read"}
			}
			if m.fileIO(ctx, module, 2, handle, pointer, length) != -1 {
				t.Fatal("write fault was accepted")
			}
			m.config.Authorize = authorize
			call.entry.Manifest.Capabilities = capabilities
			input, _ := json.Marshal(map[string]uint32{"handle": handle})
			if _, err := m.storageCall(ctx, call, "storage.commit-write", input); err == nil {
				t.Fatal("failed write published a partial replacement")
			}
			value, err := call.entry.storage.ReadFile("state")
			if err != nil || string(value) != "original" {
				t.Fatal("failed write changed committed data")
			}
			entries, err := os.ReadDir(filepath.Join(m.config.DataDirectory, "fixture"))
			if err != nil || len(entries) != 1 {
				t.Fatal("failed write retained staging data")
			}
		})
	}
}

func TestReaderRejectsUnexpectedTruncation(t *testing.T) {
	m, call, ctx, module := streamFixture(t)
	if err := call.entry.storage.WriteFile("state", []byte("complete"), 0600); err != nil {
		t.Fatal(err)
	}
	handle := streamControl(t, m, call, ctx, "storage.open-read", map[string]string{"name": "state"})
	if err := os.Truncate(filepath.Join(m.config.DataDirectory, "fixture", "state"), 0); err != nil {
		t.Fatal(err)
	}
	if m.fileIO(ctx, module, 1, handle, 0, 8) != -1 {
		t.Fatal("truncated snapshot reported successful EOF")
	}
}

func TestInventorySkipsOnlyThisInvocationsStagingFile(t *testing.T) {
	m, call, ctx, _ := streamFixture(t)
	orphan := ".piped-write-0123456789abcdef0123456789abcdef"
	if err := call.entry.storage.WriteFile(orphan, []byte("unknown"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.storageCall(ctx, call, "storage.list", json.RawMessage(`{}`)); err == nil {
		t.Fatal("unknown staging file silently hidden from inventory")
	}
	if err := call.entry.storage.Remove(orphan); err != nil {
		t.Fatal(err)
	}
	streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "state"})
	if _, err := m.storageCall(ctx, call, "storage.list", json.RawMessage(`{}`)); err != nil {
		t.Fatal("active staging file rejected", err)
	}
}

func TestInvalidFileHandlesConsumeTheCallBudget(t *testing.T) {
	m, call, ctx, module := streamFixture(t)
	call.fileCalls = 65568 - 1
	if m.fileIO(ctx, module, 2, 999, 0, 1) != -1 || call.fileCalls != 65568 {
		t.Fatal("invalid handle bypassed call accounting")
	}
	if m.fileIO(ctx, module, 2, 999, 0, 1) != -1 || call.fileCalls != 65568 {
		t.Fatal("exhausted call budget did not remain bounded")
	}
}

func TestInlineOperationsDoNotConsumePublicStreamHandles(t *testing.T) {
	m, call, ctx, _ := streamFixture(t)
	if err := call.entry.storage.WriteFile("state", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		streamControl(t, m, call, ctx, "storage.open-read", map[string]string{"name": "state"})
	}
	if _, err := m.storageCall(ctx, call, "storage.write", json.RawMessage(`{"name":"state","data":"bmV3"}`)); err != nil {
		t.Fatal("inline replacement with two open readers", err)
	}
	result, err := m.storageCall(ctx, call, "storage.read", json.RawMessage(`{"name":"state"}`))
	if err != nil || string(result.([]byte)) != "new" {
		t.Fatal("inline read with two open readers", err)
	}
	if len(call.streams) != 2 {
		t.Fatal("inline operations leaked handles")
	}
}
