package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/tetratelabs/wazero/api"
	"piped/internal/store"
)

type unavailableGuestMemory struct {
	api.Memory
	readCalls, failRead int
	failWrite           bool
}

func (m *unavailableGuestMemory) Read(offset, count uint32) ([]byte, bool) {
	m.readCalls++
	if m.readCalls == m.failRead {
		return nil, false
	}
	return m.Memory.Read(offset, count)
}
func (m *unavailableGuestMemory) Write(offset uint32, data []byte) bool {
	if m.failWrite {
		return false
	}
	return m.Memory.Write(offset, data)
}

type guestModuleMemory struct {
	api.Module
	memory api.Memory
}

func (m guestModuleMemory) Memory() api.Memory { return m.memory }

func TestHostBoundaryRejectsMissingAuthorityMemoryAndMalformedRequests(t *testing.T) {
	m, call, ctx, module := streamFixture(t)
	call.entry.Manifest.Capabilities = []string{"hosts:read"}
	calls := 0
	m.config.Dispatch = func(context.Context, store.Actor, string, json.RawMessage) (any, error) {
		calls++
		return map[string]bool{"ok": true}, nil
	}
	request := []byte(`{"method":"hosts.list","input":{}}`)
	if !module.Memory().Write(0, request) {
		t.Fatal("fixture memory unavailable")
	}
	for _, tc := range []struct {
		name            string
		ctx             context.Context
		module          api.Module
		pointer, length uint32
	}{
		{"no invocation", context.Background(), module, 0, uint32(len(request))},
		{"no memory", ctx, guestModuleMemory{Module: module}, 0, uint32(len(request))},
		{"request outside memory", ctx, module, 0xffffffff, uint32(len(request))},
		{"request over limit", ctx, module, 0, 65537},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if n := m.hostCall(tc.ctx, tc.module, tc.pointer, tc.length, 4096, 512); n != 0 || calls != 0 {
				t.Fatal("invalid host call performed application work", n, calls)
			}
		})
	}
	for _, request := range []string{`{"unknown":true}`, `{"method":"hosts.list","input":{}} {}`} {
		if !module.Memory().Write(0, []byte(request)) {
			t.Fatal("fixture memory unavailable")
		}
		if m.hostCall(ctx, module, 0, uint32(len(request)), 4096, 512) != 0 || calls != 0 {
			t.Fatal("malformed request performed application work")
		}
	}
	if !module.Memory().Write(0, request) {
		t.Fatal("fixture memory unavailable")
	}
	m.config.Dispatch = nil
	n := m.hostCall(ctx, module, 0, uint32(len(request)), 4096, 512)
	encoded, ok := module.Memory().Read(4096, n)
	var result struct {
		Error string `json:"error"`
	}
	if n == 0 || !ok || json.Unmarshal(encoded, &result) != nil || result.Error != "plugin operation denied or failed" {
		t.Fatal("missing dispatcher did not fail closed", string(encoded))
	}
	m.config.Dispatch = func(context.Context, store.Actor, string, json.RawMessage) (any, error) { return func() {}, nil }
	if m.hostCall(ctx, module, 0, uint32(len(request)), 4096, 512) != 0 {
		t.Fatal("unencodable host result was delivered")
	}
	memory := &unavailableGuestMemory{Memory: module.Memory(), failWrite: true}
	m.config.Dispatch = func(context.Context, store.Actor, string, json.RawMessage) (any, error) { return true, nil }
	if m.hostCall(ctx, guestModuleMemory{Module: module, memory: memory}, 0, uint32(len(request)), 4096, 512) != 0 {
		t.Fatal("failed guest memory write reported success")
	}
}

func TestGuestMemoryDisappearingDuringFileTransferPoisonsWriter(t *testing.T) {
	for _, scenario := range []string{"write memory disappears", "read destination disappears"} {
		t.Run(scenario, func(t *testing.T) {
			m, call, ctx, module := streamFixture(t)
			writable := scenario == "write memory disappears"
			method := "storage.open-write"
			if !writable {
				method = "storage.open-read"
				if err := call.entry.storage.WriteFile("state", []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			handle := streamControl(t, m, call, ctx, method, map[string]string{"name": "state"})
			memory := &unavailableGuestMemory{Memory: module.Memory(), failRead: 2}
			operation := uint32(2)
			if !writable {
				memory.failRead = 0
				memory.failWrite = true
				operation = 1
			}
			if m.fileIO(ctx, guestModuleMemory{Module: module, memory: memory}, operation, handle, 0, 1) != -1 || !call.streams[handle].failed {
				t.Fatal("unavailable memory reported a successful transferable stream")
			}
		})
	}
}

func TestPluginCatalogAndDocumentsRespectFreshAuthority(t *testing.T) {
	mft := manifest()
	mft.Backend = ""
	mft.Actions = []string{}
	m := fixtureManager(t, mft, nil, Config{})
	for _, selection := range [][3]string{{"missing", "main", "heading"}, {"fixture", "missing", "heading"}, {"fixture", "main", "heading"}} {
		if _, err := m.Document(context.Background(), store.Actor{}, selection[0], selection[1], selection[2]); err == nil {
			t.Fatal("unavailable custom document accepted", selection)
		}
	}
	m.config.Authorize = func(context.Context, store.Actor, string) error { return store.ErrUnauthorized }
	if _, err := m.List(context.Background(), store.Actor{}); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("catalog bypassed fresh authority", err)
	}
	if _, err := m.Document(context.Background(), store.Actor{}, "fixture", "main", "heading"); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("document bypassed fresh authority", err)
	}
	if _, err := m.SecretMetadata(context.Background(), store.Actor{}, "fixture"); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("secret metadata bypassed fresh authority", err)
	}
	if _, err := m.SaveSecrets(context.Background(), store.Actor{}, "fixture", 0, nil); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("secret mutation bypassed fresh authority", err)
	}
}

func TestCallStackListenerCannotRunWithoutInvocationBudget(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("guest stack entered without invocation budget")
		}
	}()
	(callBudget{}).Before(context.Background(), nil, nil, nil, nil)
}
