//go:build development

package integration

import (
	"strings"
	"testing"

	"piped/internal/store"
)

func TestPluginSecretsDevelopmentTransportIsolation(t *testing.T) {
	h := pluginStorageHarness(t, true)
	cookie := h.login(t, "admin", testPassword)
	_, token := h.issueKey(t, store.ScopePluginsRead, store.ScopePluginsWrite, store.ScopePluginsInvoke, store.ScopePluginsSecrets)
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
