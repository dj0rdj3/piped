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
		API: 1, ID: "fixture", Name: "Fixture", Version: "1", Backend: "backend.wasm", Configurations: true,
		Secrets:        []string{"token", "address"},
		Capabilities:   []string{"secrets:read", "storage:read", "storage:write", "http:request", "hosts:read"},
		Actions:        []string{"secret", "files", "echo", "preview-options", "matches"},
		ConnectionTest: "echo",
		Connections:    []plugins.Connection{{ID: "provider", OriginSecret: "address", AuthorizationSecret: "token", Paths: []string{"/inventory"}}},
		Reports:        []string{"files"},
		Views: []plugins.View{{
			ID: "main", Title: "Main",
			Components: []plugins.Component{{ID: "result", Type: "text", Label: "Result", Text: "Fixture"}, {ID: "options", Type: "form", Label: "Save", Action: "files", PreviewAction: "preview-options", Fields: []plugins.Field{{ID: "value", Type: "text", Label: "Value"}}}},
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

func TestDraftConnectionTransportNeverSavesOrReturnsValues(t *testing.T) {
	h := pluginStorageHarness(t, false)
	cookie := h.login(t, "admin", testPassword)
	path := "/api/plugins/fixture/connection-test"
	payload := map[string]any{"version": 0, "secrets": []map[string]any{{"name": "token", "value": "unsaved-private-token"}}}
	expect(t, h.request("POST", path, payload, nil), 401)
	result := h.request("POST", path, payload, cookie)
	expect(t, result, 204)
	if result.Body.Len() != 0 {
		t.Fatal("test returned plugin output or draft values", result.Body.String())
	}
	metadata := h.request("GET", "/api/plugins/fixture/secrets", nil, cookie)
	expect(t, metadata, 200)
	if !strings.Contains(metadata.Body.String(), `"version":0`) || !strings.Contains(metadata.Body.String(), `"secret_names":[]`) {
		t.Fatal("test persisted draft values", metadata.Body.String())
	}
	for _, scopes := range [][]string{{store.ScopePluginsInvoke}, {store.ScopePluginsSecrets}, {store.ScopePluginsRead}} {
		_, key := h.createPersonalKey(t, cookie, scopes...)
		expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/connection-test", key, payload, nil), 403)
	}
	_, key := h.createPersonalKey(t, cookie, store.ScopePluginsInvoke, store.ScopePluginsSecrets)
	expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/connection-test", key, payload, nil), 204)
	expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/echo", key, map[string]any{"input": map[string]any{}}, nil), 403)
	expect(t, h.request("POST", path, map[string]any{"unexpected": true}, cookie), 400)
	expect(t, h.request("POST", path, map[string]any{"version": -1}, cookie), 400)
	expect(t, h.request("POST", "/api/plugins/missing/connection-test", payload, cookie), 404)
	expect(t, h.request("PUT", "/api/plugins/fixture/secrets", payload, cookie), 200)
	expect(t, h.request("POST", path, payload, cookie), 409)
	payload["version"] = 1
	expect(t, h.request("POST", path, payload, cookie), 204)
}

func TestPluginActionReportHTTPAuthority(t *testing.T) {
	h := pluginStorageHarness(t, false)
	cookie := h.login(t, "admin", testPassword)
	path := "/api/plugins/fixture/reports/files"
	expect(t, h.request("GET", path, nil, nil), 401)
	w := h.request("GET", path, nil, cookie)
	expect(t, w, 200)
	if !strings.Contains(w.Body.String(), `"state":"never"`) {
		t.Fatal(w.Body.String())
	}
	expect(t, h.request("GET", "/api/plugins/fixture/reports/secret", nil, cookie), 403)
	_, token := h.createPersonalKey(t, cookie, store.ScopePluginsInvoke)
	expect(t, h.bearerRequest("GET", "/api/v1/plugins/fixture/reports/files", token, nil, nil), 200)
	_, read := h.createPersonalKey(t, cookie, store.ScopePluginsRead)
	expect(t, h.bearerRequest("GET", "/api/v1/plugins/fixture/reports/files", read, nil, nil), 403)
}

func TestPreviewTransportIsReadOnlyAndScoped(t *testing.T) {
	h := pluginStorageHarness(t, false)
	cookie := h.login(t, "admin", testPassword)
	path := "/api/plugins/fixture/actions/preview-options/preview"
	payload := map[string]any{"version": 0, "secrets": []map[string]any{{"name": "token", "value": "unsaved-private-token"}}, "input": map[string]any{"value": "draft"}}
	expect(t, h.request("POST", path, payload, nil), 401)
	response := h.request("POST", path, payload, cookie)
	expect(t, response, 200)
	if !strings.Contains(response.Body.String(), `"settings":{"value":"draft"}`) || strings.Contains(response.Body.String(), "unsaved-private-token") {
		t.Fatal("preview output invalid", response.Body.String())
	}
	for _, scopes := range [][]string{{store.ScopePluginsInvoke}, {store.ScopePluginsSecrets}} {
		_, key := h.createPersonalKey(t, cookie, scopes...)
		expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/preview-options/preview", key, payload, nil), 403)
	}
	_, key := h.createPersonalKey(t, cookie, store.ScopePluginsInvoke, store.ScopePluginsSecrets)
	expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/preview-options/preview", key, payload, nil), 200)
	expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/preview-options", key, map[string]any{"input": map[string]any{}}, nil), 403)
	expect(t, h.request("POST", path, map[string]any{"unexpected": true}, cookie), 400)
	expect(t, h.request("POST", path, map[string]any{"version": -1}, cookie), 400)
	expect(t, h.request("POST", "/api/plugins/fixture/actions/files/preview", payload, cookie), 404)
	metadata := h.request("GET", "/api/plugins/fixture/secrets", nil, cookie)
	expect(t, metadata, 200)
	if !strings.Contains(metadata.Body.String(), `"version":0`) || !strings.Contains(metadata.Body.String(), `"secret_names":[]`) {
		t.Fatal("preview saved draft", metadata.Body.String())
	}
}

func TestHostMatchingThroughBrowserAndPersonalAPI(t *testing.T) {
	h := pluginStorageHarness(t, false)
	cookie := h.login(t, "admin", testPassword)
	payload := map[string]any{"input": map[string]any{"source": strings.Repeat("a", 64), "candidates": []map[string]string{{"remote_id": "qemu/100", "name": "app"}}}}
	result := h.request("POST", "/api/plugins/fixture/actions/matches", payload, cookie)
	expect(t, result, 200)
	if !strings.Contains(result.Body.String(), `"matches":[false]`) || !strings.Contains(result.Body.String(), `"denied":false`) {
		t.Fatal("browser host match failed", result.Body.String())
	}
	for _, read := range []bool{false, true} {
		scopes := []string{store.ScopePluginsInvoke}
		if read {
			scopes = append(scopes, store.ScopeHostsRead)
		}
		_, key := h.createPersonalKey(t, cookie, scopes...)
		result = h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/matches", key, payload, nil)
		expect(t, result, 200)
		var reply struct {
			Data struct {
				Denied  bool   `json:"denied"`
				Matches []bool `json:"matches"`
			} `json:"data"`
		}
		if err := json.Unmarshal(result.Body.Bytes(), &reply); err != nil || reply.Data.Denied == read || read && (len(reply.Data.Matches) != 1 || reply.Data.Matches[0]) {
			t.Fatal("personal host match scope bypass", result.Body.String(), err)
		}
	}
}

func TestPluginConfigurationsThroughBrowserAndPersonalAPI(t *testing.T) {
	h := pluginStorageHarness(t, false)
	cookie := h.login(t, "admin", testPassword)
	path := "/api/plugins/fixture/configurations"
	expect(t, h.request("GET", path, nil, nil), 401)
	expect(t, h.request("POST", path, map[string]any{"name": "Lab"}, nil), 401)
	expect(t, h.request("GET", path, nil, cookie), 200)
	expect(t, h.request("POST", path, map[string]any{"unknown": true}, cookie), 400)
	expect(t, h.request("POST", path, map[string]any{"name": " "}, cookie), 400)
	created := h.request("POST", path, map[string]any{"name": "Lab"}, cookie)
	expect(t, created, 201)
	var value plugins.Package
	if err := json.Unmarshal(created.Body.Bytes(), &value); err != nil || value.ConfigurationID == "" || value.Manifest.ID != "fixture" {
		t.Fatal("invalid configuration response", err)
	}
	id := value.ConfigurationID
	expect(t, h.request("GET", "/api/plugins/"+id+"/secrets", nil, cookie), 200)
	expect(t, h.request("GET", "/api/plugins/missing/configurations", nil, cookie), 404)
	expect(t, h.request("DELETE", path+"/fixture", nil, cookie), 404)
	expect(t, h.request("DELETE", path+"/missing", nil, cookie), 404)
	expect(t, h.request("DELETE", path+"/"+id, nil, cookie), 204)
	expect(t, h.request("GET", "/api/plugins/"+id+"/secrets", nil, cookie), 404)
}

func TestConfigurationPersonalKeyScopes(t *testing.T) {
	h := pluginStorageHarness(t, false)
	cookie := h.login(t, "admin", testPassword)
	_, read := h.createPersonalKey(t, cookie, store.ScopePluginsRead)
	path := "/api/v1/plugins/fixture/configurations"
	expect(t, h.bearerRequest("GET", path, read, nil, nil), 200)
	expect(t, h.bearerRequest("POST", path, read, map[string]any{"name": "No"}, nil), 403)
	_, write := h.createPersonalKey(t, cookie, store.ScopePluginsWrite)
	created := h.bearerRequest("POST", path, write, map[string]any{"name": "Lab"}, nil)
	expect(t, created, 201)
	var value plugins.Package
	if err := json.Unmarshal(created.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	expect(t, h.bearerRequest("GET", path, write, nil, nil), 403)
	expect(t, h.bearerRequest("DELETE", path+"/"+value.ConfigurationID, write, nil, nil), 403)
	_, all := h.createPersonalKey(t, cookie, store.ScopePluginsWrite, store.ScopePluginsInvoke, store.ScopePluginsSecrets, store.ScopeHostsRead)
	expect(t, h.bearerRequest("DELETE", path+"/"+value.ConfigurationID, all, nil, nil), 204)
}
