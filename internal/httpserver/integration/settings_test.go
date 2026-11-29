package integration

import (
	"encoding/json"
	"net/http"
	"testing"

	"piped/internal/store"
)

func TestSettingsValidationPersistenceAndSessionSecurity(t *testing.T) {
	h := newHarness(t, false)
	settings := store.UserSettings{AccentColor: "sky", TerminalFont: "consolas", TerminalFontSize: 16}
	expect(t, h.request("PUT", "/api/settings", settings, nil), 401)
	cookie := h.login(t, "admin", testPassword)
	expect(t, h.request("PUT", "/api/settings", settings, cookie), 200)
	w := h.request("GET", "/api/auth/me", nil, cookie)
	expect(t, w, 200)
	var result struct {
		User store.User `json:"user"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.User.Settings != settings {
		t.Fatalf("saved settings missing from current user: %s %v", w.Body.String(), err)
	}
	for _, invalid := range []map[string]any{
		{},
		{"terminal_font": "system", "terminal_font_size": 12},
		{"accent_color": "url(https://example.invalid)", "terminal_font": "system", "terminal_font_size": 12},
		{"accent_color": "lime", "terminal_font": "system"},
		{"accent_color": "lime", "terminal_font": "unknown", "terminal_font_size": 12},
		{"accent_color": "lime", "terminal_font": "system", "terminal_font_size": 9},
		{"accent_color": "lime", "terminal_font": "system", "terminal_font_size": 33},
		{"accent_color": "lime", "terminal_font": "system", "terminal_font_size": 12.5},
		{"accent_color": "lime", "terminal_font": "system", "terminal_font_size": "12"},
		{"accent_color": "lime", "terminal_font": "system", "terminal_font_size": 12, "user_id": 2},
	} {
		expect(t, h.request("PUT", "/api/settings", invalid, cookie), 400)
	}
	// Browser mutations retain the existing same-origin/custom-header protection.
	expect(t, h.bearerRequest("PUT", "/api/settings", "", settings, func(r *http.Request) {
		r.AddCookie(cookie)
		r.Header.Set("Origin", "https://attacker.invalid")
	}), 403)
	expect(t, h.bearerRequest("PUT", "/api/settings", "", settings, func(r *http.Request) {
		r.AddCookie(cookie)
		r.Header.Set("Origin", h.origin)
	}), 403)
	expect(t, h.request("POST", "/api/auth/logout", nil, cookie), 204)
	expect(t, h.request("PUT", "/api/settings", settings, cookie), 401)
	cookie = h.login(t, "admin", testPassword)
	w = h.request("GET", "/api/auth/me", nil, cookie)
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.User.Settings != settings {
		t.Fatalf("settings did not survive sign-in: %s %v", w.Body.String(), err)
	}
}

func TestSettingsBearerScopeAndOwner(t *testing.T) {
	h := newHarness(t, true)
	cookie := h.login(t, "admin", testPassword)
	_, readToken := h.createPersonalKey(t, cookie, store.ScopeUsersRead)
	_, writeToken := h.createPersonalKey(t, cookie, store.ScopeUsersWrite)
	settings := store.UserSettings{AccentColor: "rose", TerminalFont: "menlo", TerminalFontSize: 20}
	expect(t, h.bearerRequest("PUT", "/api/v1/settings", readToken, settings, nil), 403)
	expect(t, h.bearerRequest("PUT", "/api/v1/settings", writeToken, settings, nil), 200)
	w := h.bearerRequest("GET", "/api/v1/me", writeToken, nil, nil)
	expect(t, w, 200)
	var result struct {
		User store.User `json:"user"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.User.Settings != settings {
		t.Fatalf("bearer identity did not load saved settings: %s %v", w.Body.String(), err)
	}
	expect(t, h.request("POST", "/api/users", map[string]string{
		"username": "other", "password": testPassword, "current_password": testPassword,
	}, cookie), 201)
	otherCookie := h.login(t, "other", testPassword)
	w = h.request("GET", "/api/auth/me", nil, otherCookie)
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.User.Settings != store.DefaultUserSettings() {
		t.Fatalf("another user's preferences were changed: %s %v", w.Body.String(), err)
	}
}
