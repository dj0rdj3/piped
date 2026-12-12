//go:build development

package integration

import (
	"context"
	"encoding/json"
	"testing"

	"piped/internal/store"
)

func TestDevelopmentSettingsScopeAndPersistence(t *testing.T) {
	h := newHarness(t, false, true)
	readKey, readToken := h.issueKey(t, store.ScopeUsersRead)
	writeKey, writeToken := h.issueKey(t, store.ScopeUsersWrite)
	t.Cleanup(func() {
		for _, id := range []string{readKey.ID, writeKey.ID} {
			if err := store.RevokeLocalAPIKey(context.Background(), h.store, id); err != nil {
				t.Error(err)
			}
		}
	})
	settings := store.UserSettings{AccentColor: "emerald", TerminalFont: "liberation", TerminalFontSize: 22}
	expect(t, h.bearerRequest("PUT", "/api/development/v1/settings", readToken, settings, nil), 403)
	expect(t, h.bearerRequest("PUT", "/api/development/v1/settings", writeToken, settings, nil), 200)
	w := h.bearerRequest("GET", "/api/development/v1/me", writeToken, nil, nil)
	expect(t, w, 200)
	var result struct {
		User store.User `json:"user"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.User.Settings != settings {
		t.Fatalf("development API did not persist preferences: %s %v", w.Body.String(), err)
	}
	expect(t, h.bearerRequest("PUT", "/api/v1/settings", writeToken, settings, nil), 401)
}
