package plugins

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"piped/internal/store"
)

var fixtureOnce sync.Once
var fixtureCode []byte
var fixtureError error

func guest(t *testing.T) []byte {
	t.Helper()
	fixtureOnce.Do(func() {
		file := filepath.Join(t.TempDir(), "guest.wasm")
		command := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-o", file, "../../tests/_go/internal/plugins/testdata/guest/main.go")
		command.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=")
		var output []byte
		output, fixtureError = command.CombinedOutput()
		if fixtureError != nil {
			fixtureError = errors.New(string(output))
			return
		}
		fixtureCode, fixtureError = os.ReadFile(file)
	})
	if fixtureError != nil {
		t.Fatal(fixtureError)
	}
	return fixtureCode
}

func manifest() Manifest {
	return Manifest{API: 1, ID: "fixture", Name: "Fixture", Version: "1.0.0", Backend: "backend.wasm", Capabilities: []string{},
		Actions: []string{"echo", "inspect", "hosts", "write", "unknown", "loop", "flood", "malformed", "error", "memory"},
		Views:   []View{{ID: "main", Title: "Fixture", Components: []Component{{ID: "heading", Type: "text", Label: "Result", Text: "Fixture"}}}}}
}

func archive(t *testing.T, m Manifest, code []byte) []byte {
	t.Helper()
	contents, _ := json.Marshal(m)
	files := map[string][]byte{"manifest.json": contents}
	if m.Backend != "" {
		files[m.Backend] = code
	}
	for _, v := range m.Views {
		for _, c := range v.Components {
			if c.Type == "custom" {
				files[c.Document] = []byte("<button onclick=\"PipedPlugin.invoke('echo',{value:'custom'}).then(result=>document.body.textContent=JSON.stringify(result))\">Run custom</button>")
			}
		}
	}
	return makeArchive(t, files)
}

func makeArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for name, data := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func fixtureManager(t *testing.T, m Manifest, code []byte, config Config) *Manager {
	t.Helper()
	data := archive(t, m, code)
	config.Directory = t.TempDir()
	if err := os.WriteFile(filepath.Join(config.Directory, "fixture.piped-plugin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	config.Approvals = map[string]string{"fixture": hex.EncodeToString(digest[:])}
	if config.Authorize == nil {
		config.Authorize = func(context.Context, store.Actor, string) error { return nil }
	}
	manager, err := New(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	return manager
}

func TestWASIProtocolAndIsolation(t *testing.T) {
	t.Setenv("PIPED_PLUGIN_TEST_SECRET", "must-not-reach-guest")
	m := fixtureManager(t, manifest(), guest(t), Config{})
	result, err := m.Invoke(context.Background(), store.Actor{}, "fixture", "echo", json.RawMessage(`{"value":"<script>\u00e9</script>"}`))
	if err != nil || !bytes.Contains(result.Data["input"], []byte(`\u003cscript\u003e`)) {
		t.Fatalf("echo: %v %#v", err, result)
	}
	result, err = m.Invoke(context.Background(), store.Actor{}, "fixture", "inspect", json.RawMessage(`{}`))
	if err != nil || string(result.Data["filesystem_denied"]) != "true" || string(result.Data["environment_empty"]) != "true" {
		t.Fatalf("sandbox: %v %#v", err, result)
	}
	result, err = m.Invoke(context.Background(), store.Actor{}, "fixture", "unknown", json.RawMessage(`{}`))
	if err != nil || string(result.Data["denied"]) != "true" {
		t.Fatalf("unknown host call: %v %#v", err, result)
	}
}

func TestCapabilityAndActorAreBothRequired(t *testing.T) {
	code := guest(t)
	for _, operation := range []struct{ name, scope, method, action string }{
		{"read", store.ScopeHostsRead, "hosts.list", "hosts"},
		{"write", store.ScopeHostsWrite, "hosts.save", "write"},
	} {
		t.Run(operation.name, func(t *testing.T) {
			for _, grant := range []bool{false, true} {
				for _, authorized := range []bool{false, true} {
					t.Run(strings.Join([]string{map[bool]string{true: "grant", false: "no-grant"}[grant], map[bool]string{true: "authorized", false: "unauthorized"}[authorized]}, "/"), func(t *testing.T) {
						mft := manifest()
						if grant {
							mft.Capabilities = []string{operation.scope}
						}
						calls := 0
						m := fixtureManager(t, mft, code, Config{Authorize: func(_ context.Context, actor store.Actor, scope string) error {
							if scope == operation.scope && (!authorized || actor.ID != 7) {
								return store.ErrForbidden
							}
							return nil
						}, Dispatch: func(_ context.Context, actor store.Actor, method string, _ json.RawMessage) (any, error) {
							calls++
							if actor.ID != 7 || method != operation.method {
								t.Fatal("wrong actor or method")
							}
							return []map[string]string{{"name": "fixture"}}, nil
						}})
						result, err := m.Invoke(context.Background(), store.Actor{User: store.User{ID: 7}}, "fixture", operation.action, json.RawMessage(`{}`))
						if err != nil {
							t.Fatal(err)
						}
						if calls != map[bool]int{true: 1, false: 0}[grant && authorized] || string(result.Data["denied"]) != map[bool]string{true: "false", false: "true"}[grant && authorized] {
							t.Fatalf("capability bypass: calls=%d %#v", calls, result)
						}
					})
				}
			}
		})
	}
}

func TestReadAndWriteCapabilitiesDoNotGrantEachOther(t *testing.T) {
	for _, operation := range []struct{ grant, action string }{
		{store.ScopeHostsRead, "write"},
		{store.ScopeHostsWrite, "hosts"},
	} {
		t.Run(operation.grant, func(t *testing.T) {
			mft := manifest()
			mft.Capabilities = []string{operation.grant}
			calls := 0
			m := fixtureManager(t, mft, guest(t), Config{Dispatch: func(context.Context, store.Actor, string, json.RawMessage) (any, error) {
				calls++
				return nil, nil
			}})
			result, err := m.Invoke(context.Background(), store.Actor{}, "fixture", operation.action, json.RawMessage(`{}`))
			if err != nil || calls != 0 || string(result.Data["denied"]) != "true" {
				t.Fatalf("cross-capability access: calls=%d result=%v err=%v", calls, result, err)
			}
		})
	}
}

func TestRuntimeLimitsAndCircuitBreaker(t *testing.T) {
	code := guest(t)
	for _, action := range []string{"flood", "malformed", "error", "memory", "loop"} {
		t.Run(action, func(t *testing.T) {
			m := fixtureManager(t, manifest(), code, Config{})
			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			defer cancel()
			_, err := m.Invoke(ctx, store.Actor{}, "fixture", action, json.RawMessage(`{}`))
			if err == nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("unbounded or exposed failure: %v", err)
			}
		})
	}
	m := fixtureManager(t, manifest(), code, Config{})
	for range 5 {
		_, _ = m.Invoke(context.Background(), store.Actor{}, "fixture", "malformed", json.RawMessage(`{}`))
	}
	list, err := m.List(context.Background(), store.Actor{})
	if err != nil || list[0].State != "failed" || list[0].Enabled {
		t.Fatalf("circuit breaker: %v %#v", err, list)
	}
	if _, err := m.Invoke(context.Background(), store.Actor{}, "fixture", "echo", json.RawMessage(`{}`)); err == nil {
		t.Fatal("failed plugin executed")
	}
}

func TestShutdownCancelsAndJoinsGuest(t *testing.T) {
	entered := make(chan struct{})
	var once sync.Once
	mft := manifest()
	mft.Capabilities = []string{"hosts:read"}
	m := fixtureManager(t, mft, guest(t), Config{Dispatch: func(ctx context.Context, _ store.Actor, _ string, _ json.RawMessage) (any, error) {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = m.Invoke(context.Background(), store.Actor{}, "fixture", "hosts", json.RawMessage(`{}`))
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("guest did not enter host operation")
	}
	m.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not join guest")
	}
	if _, err := m.Invoke(context.Background(), store.Actor{}, "fixture", "echo", json.RawMessage(`{}`)); err == nil {
		t.Fatal("closed manager ran plugin")
	}
}

func TestRevocationRejectsResult(t *testing.T) {
	var calls atomic.Int32
	m := fixtureManager(t, manifest(), guest(t), Config{Authorize: func(context.Context, store.Actor, string) error {
		if calls.Add(1) > 1 {
			return store.ErrUnauthorized
		}
		return nil
	}})
	if _, err := m.Invoke(context.Background(), store.Actor{}, "fixture", "echo", json.RawMessage(`{}`)); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatalf("revoked result returned: %v", err)
	}
}

func TestGlobalExecutionLimitRejectsExcessWork(t *testing.T) {
	entered := make(chan struct{}, 4)
	manifest := manifest()
	manifest.Capabilities = []string{"hosts:read"}
	m := fixtureManager(t, manifest, guest(t), Config{Dispatch: func(ctx context.Context, _ store.Actor, _ string, _ json.RawMessage) (any, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	var workers sync.WaitGroup
	for range 4 {
		workers.Go(func() {
			_, _ = m.Invoke(context.Background(), store.Actor{}, "fixture", "hosts", json.RawMessage(`{}`))
		})
	}
	for range 4 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("guest did not enter")
		}
	}
	if _, err := m.Invoke(context.Background(), store.Actor{}, "fixture", "echo", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("concurrency cap failed: %v", err)
	}
	m.Close()
	workers.Wait()
}
