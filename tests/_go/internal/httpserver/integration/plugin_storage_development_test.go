//go:build development

package integration

import (
	"encoding/json"
	"strings"
	"testing"

	"piped/internal/store"
)

func TestPluginSecretsDevelopmentTransportIsolation(t *testing.T) {
	h := pluginStorageHarness(t, true)
	cookie := h.login(t, "admin", testPassword)
	_, token := h.issueKey(t, store.ScopePluginsRead, store.ScopePluginsWrite, store.ScopePluginsInvoke, store.ScopePluginsSecrets)
	draft := map[string]any{"version": 0, "secrets": []map[string]any{{"name": "token", "value": "unsaved-development-token"}}}
	expect(t, h.bearerRequest("POST", "/api/development/v1/plugins/fixture/connection-test", token, draft, nil), 204)
	expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/connection-test", token, draft, nil), 401)
	expect(t, h.request("POST", "/api/development/v1/plugins/fixture/connection-test", draft, cookie), 401)
	expect(t, h.bearerRequest("GET", "/api/development/v1/plugins/fixture/reports/files", token, nil, nil), 200)
	expect(t, h.bearerRequest("GET", "/api/v1/plugins/fixture/reports/files", token, nil, nil), 401)
	preview := map[string]any{"version": 0, "input": map[string]any{"value": "draft"}}
	expect(t, h.bearerRequest("POST", "/api/development/v1/plugins/fixture/actions/preview-options/preview", token, preview, nil), 200)
	expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/preview-options/preview", token, preview, nil), 401)
	expect(t, h.request("POST", "/api/development/v1/plugins/fixture/actions/preview-options/preview", preview, cookie), 401)
	path := "/api/development/v1/plugins/fixture/secrets"
	payload := map[string]any{"version": 0, "secrets": []map[string]any{{"name": "token", "value": "fixture-private-token"}}}
	expect(t, h.request("GET", path, nil, cookie), 401)
	expect(t, h.bearerRequest("GET", "/api/v1/plugins/fixture/secrets", token, nil, nil), 401)
	expect(t, h.bearerRequest("PUT", path, token, payload, nil), 200)
	metadata := h.bearerRequest("GET", path, token, nil, nil)
	expect(t, metadata, 200)
	if strings.Contains(metadata.Body.String(), "fixture-private-token") {
		t.Fatal("development API exposed secret")
	}
	invoke := map[string]any{"input": map[string]string{"name": "token"}}
	result := h.bearerRequest("POST", "/api/development/v1/plugins/fixture/actions/secret", token, invoke, nil)
	expect(t, result, 200)
	if !strings.Contains(result.Body.String(), `"matches":true`) {
		t.Fatal("development backend secret access failed")
	}
}

func TestHostMatchingDevelopmentTransportIsolation(t *testing.T) {
	h := pluginStorageHarness(t, true)
	cookie := h.login(t, "admin", testPassword)
	_, token := h.issueKey(t, store.ScopePluginsInvoke, store.ScopeHostsRead)
	payload := map[string]any{"input": map[string]any{"source": strings.Repeat("a", 64), "candidates": []map[string]string{{"remote_id": "qemu/100", "name": "app"}}}}
	result := h.bearerRequest("POST", "/api/development/v1/plugins/fixture/actions/matches", token, payload, nil)
	expect(t, result, 200)
	if !strings.Contains(result.Body.String(), `"matches":[false]`) || !strings.Contains(result.Body.String(), `"denied":false`) {
		t.Fatal("development host matching failed", result.Body.String())
	}
	expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/matches", token, payload, nil), 401)
	expect(t, h.request("POST", "/api/development/v1/plugins/fixture/actions/matches", payload, cookie), 401)
}

func TestConfigurationDevelopmentNamespaceIsolation(t *testing.T) {
	h := pluginStorageHarness(t, true)
	cookie := h.login(t, "admin", testPassword)
	_, token := h.issueKey(t, store.ScopePluginsRead, store.ScopePluginsWrite, store.ScopePluginsInvoke, store.ScopePluginsSecrets, store.ScopeHostsRead)
	path := "/api/development/v1/plugins/fixture/configurations"
	expect(t, h.bearerRequest("GET", path, token, nil, nil), 200)
	created := h.bearerRequest("POST", path, token, map[string]any{"name": "Development"}, nil)
	expect(t, created, 201)
	var value struct {
		ID string `json:"configuration_id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &value); err != nil || value.ID == "" {
		t.Fatal("missing configuration", err)
	}
	expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/configurations", token, map[string]any{"name": "Wrong namespace"}, nil), 401)
	expect(t, h.request("POST", path, map[string]any{"name": "Browser"}, cookie), 401)
	expect(t, h.bearerRequest("DELETE", path+"/"+value.ID, token, nil, nil), 204)
}
