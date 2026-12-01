package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/httpserver"
	"piped/internal/plugins"
	"piped/internal/secrets"
	"piped/internal/store"
)

func pluginStorageHarness(t *testing.T, development bool) *harness {
	t.Helper()
	h := newHarness(t, false, development)
	directory := t.TempDir()
	codePath := filepath.Join(t.TempDir(), "guest.wasm")
	build := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-o", codePath, "../../plugins/testdata/guest/main.go")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build guest: %v %s", err, output)
	}
	code, err := os.ReadFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	manifest := plugins.Manifest{
		API: 1, ID: "fixture", Name: "Fixture", Version: "1", Backend: "backend.wasm",
		Secrets:      []string{"token"},
		Capabilities: []string{"secrets:read", "storage:read", "storage:write"},
		Actions:      []string{"secret", "files"},
		Views: []plugins.View{{
			ID: "main", Title: "Main",
			Components: []plugins.Component{{ID: "result", Type: "text", Label: "Result", Text: "Fixture"}},
		}},
	}
	encoded, _ := json.Marshal(manifest)
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	for name, data := range map[string][]byte{"manifest.json": encoded, "backend.wasm": code} {
		file, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "fixture.piped-plugin"), archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(archive.Bytes())
	vault, _ := secrets.New(bytes.Repeat([]byte{19}, 32))
	manager, err := plugins.New(context.Background(), plugins.Config{Directory: directory, DataDirectory: filepath.Join(t.TempDir(), "files"), Approvals: map[string]string{"fixture": hex.EncodeToString(digest[:])}, Store: h.store, Vault: vault, Authorize: h.store.Authorize})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	h.handler, err = httpserver.New(h.auth, httpserver.Config{Listen: "127.0.0.1:8080", Origin: h.origin, Development: development, Plugins: manager})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestPluginSecretsAndStorageThroughBrowserAndPersonalAPI(t *testing.T) {
	h := pluginStorageHarness(t, false)
	cookie := h.login(t, "admin", testPassword)
	path := "/api/plugins/fixture/secrets"
	expect(t, h.request("GET", path, nil, nil), 401)
	initial := h.request("GET", path, nil, cookie)
	expect(t, initial, 200)
	if !strings.Contains(initial.Body.String(), `"version":0`) {
		t.Fatal("invalid initial metadata")
	}
	payload := map[string]any{"version": 0, "secrets": []map[string]any{{"name": "token", "value": "fixture-private-token"}}}
	saved := h.request("PUT", path, payload, cookie)
	expect(t, saved, 200)
	if strings.Contains(saved.Body.String(), "fixture-private-token") {
		t.Fatal("write returned secret")
	}
	expect(t, h.request("PUT", path, payload, cookie), 409)
	metadata := h.request("GET", path, nil, cookie)
	expect(t, metadata, 200)
	if strings.Contains(metadata.Body.String(), "fixture-private-token") || !strings.Contains(metadata.Body.String(), `"token"`) {
		t.Fatal("invalid secret metadata")
	}
	_, limited := h.createPersonalKey(t, cookie, store.ScopePluginsInvoke)
	_, reader := h.createPersonalKey(t, cookie, store.ScopePluginsRead)
	_, writer := h.createPersonalKey(t, cookie, store.ScopePluginsWrite)
	_, caller := h.createPersonalKey(t, cookie, store.ScopePluginsInvoke, store.ScopePluginsSecrets)
	expect(t, h.bearerRequest("PUT", "/api/v1/plugins/fixture/secrets", limited, payload, nil), 403)
	expect(t, h.bearerRequest("GET", "/api/v1/plugins/fixture/secrets", reader, nil, nil), 200)
	invoke := map[string]any{"input": map[string]string{"name": "token"}}
	denied := h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/secret", limited, invoke, nil)
	expect(t, denied, 200)
	if !strings.Contains(denied.Body.String(), `"denied":true`) {
		t.Fatal("invoke-only key read secret")
	}
	result := h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/secret", caller, invoke, nil)
	expect(t, result, 200)
	if !strings.Contains(result.Body.String(), `"matches":true`) || strings.Contains(result.Body.String(), "fixture-private-token") {
		t.Fatal("backend did not consume secret safely")
	}
	preserve := map[string]any{"version": 1, "secrets": []map[string]any{{"name": "token"}}}
	expect(t, h.bearerRequest("PUT", "/api/v1/plugins/fixture/secrets", writer, preserve, nil), 200)
	file := map[string]any{"input": map[string]any{"operation": "write", "name": "state.bin", "data": []byte{0, 255, 1}}}
	expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/files", limited, file, nil), 200)
	file["input"] = map[string]any{"operation": "read", "name": "state.bin"}
	read := h.request("POST", "/api/plugins/fixture/actions/files", file, cookie)
	expect(t, read, 200)
	if !strings.Contains(read.Body.String(), `"value":"AP8B"`) {
		t.Fatal("binary storage roundtrip failed")
	}
	remove := map[string]any{"version": 2, "secrets": []map[string]any{{"name": "token", "remove": true}}}
	expect(t, h.request("PUT", path, remove, cookie), 200)
	result = h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/secret", caller, invoke, nil)
	if !strings.Contains(result.Body.String(), `"denied":true`) {
		t.Fatal("removed secret remained available")
	}
}
