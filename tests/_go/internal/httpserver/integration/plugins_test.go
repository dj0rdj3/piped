package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"piped/internal/auth"
	"piped/internal/hosts"
	"piped/internal/httpserver"
	"piped/internal/plugins"
	"piped/internal/secrets"
	"piped/internal/store"
)

func TestPluginHostDispatcherPreservesSecretsAndAuthority(t *testing.T) {
	h := newHarness(t, false)
	ctx := context.Background()
	cookie := h.login(t, "admin", testPassword)
	actor, err := h.auth.Resolve(ctx, cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := secrets.New(bytes.Repeat([]byte{19}, 32))
	if err != nil {
		t.Fatal(err)
	}
	service, err := hosts.New(ctx, h.store, vault)
	if err != nil {
		t.Fatal(err)
	}
	password := "private host password"
	host, err := service.Save(ctx, actor, "", hosts.Input{Name: "Original", Address: "example.internal", Port: 22, Username: "root", Password: &password})
	if err != nil {
		t.Fatal(err)
	}
	dispatch := httpserver.PluginHostDispatcher(service)
	input := map[string]any{"id": host.ID, "version": host.Version, "name": "Imported", "address": host.Address, "port": 22, "username": "root", "tags": []string{"proxmox"}}
	for _, field := range []string{"password", "sudo_password"} {
		input[field] = "injected"
		encoded, _ := json.Marshal(input)
		if _, err := dispatch(ctx, actor, "hosts.save", encoded); err == nil {
			t.Fatalf("accepted plugin secret field %s", field)
		}
		delete(input, field)
	}
	encoded, _ := json.Marshal(input)
	updated, err := dispatch(ctx, actor, "hosts.save", encoded)
	if err != nil {
		t.Fatal(err)
	}
	saved := updated.(store.Host)
	if saved.Name != "Imported" || !saved.HasPassword || len(saved.Tags) != 1 || saved.Tags[0] != "proxmox" {
		t.Fatalf("plugin update lost host settings: %+v", saved)
	}
	list, err := dispatch(ctx, actor, "hosts.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	public, _ := json.Marshal(list)
	if bytes.Contains(public, []byte(password)) || bytes.Contains(public, []byte("encrypted_password")) {
		t.Fatal("host secrets exposed to plugin")
	}
	_, token := h.createPersonalKey(t, cookie, store.ScopePluginsInvoke)
	limited, err := h.auth.ResolveUserAPIKey(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	deletion, _ := json.Marshal(map[string]any{"id": saved.ID, "version": saved.Version})
	if _, err := dispatch(ctx, limited, "hosts.delete", deletion); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("plugin invoke scope granted host write: %v", err)
	}
	if _, err := dispatch(ctx, actor, "hosts.save", encoded); !errors.Is(err, store.ErrHostChanged) {
		t.Fatalf("stale plugin update accepted: %v", err)
	}
	for _, tc := range []struct {
		method string
		body   json.RawMessage
	}{
		{"hosts.save", append(bytes.Clone(encoded), []byte(" {}")...)},
		{"hosts.list", json.RawMessage(`{"unknown":true}`)},
		{"hosts.delete", json.RawMessage(`{"id":true}`)},
		{"unknown.fixture", json.RawMessage(`{}`)},
	} {
		if _, err := dispatch(ctx, actor, tc.method, tc.body); err == nil {
			t.Fatal("malformed plugin request accepted", tc.method)
		}
		listed, err := service.List(ctx, actor)
		if err != nil || len(listed) != 1 || listed[0].ID != saved.ID || listed[0].Version != saved.Version || listed[0].Name != "Imported" {
			t.Fatal("invalid plugin request changed saved host", tc.method, err)
		}
		if _, err := httpserver.PluginHostDispatcher(nil)(ctx, actor, tc.method, tc.body); !errors.Is(err, store.ErrForbidden) {
			t.Fatal("missing host service accepted plugin operation", err)
		}
	}
	if _, err := dispatch(ctx, actor, "hosts.delete", deletion); err != nil {
		t.Fatal(err)
	}
}

func TestPluginTransportAuthenticationAndFrameSandbox(t *testing.T) {
	h := newHarness(t, false)
	manifest := plugins.Manifest{API: 1, ID: "fixture", Name: "Fixture", Version: "1", Actions: []string{}, Capabilities: []string{}, Views: []plugins.View{{ID: "main", Title: "Main", Components: []plugins.Component{{ID: "custom", Type: "custom", Label: "Custom", Document: "ui/main-custom.html", Height: 300}}}}}
	data, _ := json.Marshal(manifest)
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	for name, contents := range map[string][]byte{"manifest.json": data, "ui/main-custom.html": []byte("<script>document.body.textContent='custom'</script>")} {
		f, _ := z.Create(name)
		_, _ = f.Write(contents)
	}
	_ = z.Close()
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "fixture.piped-plugin"), archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(archive.Bytes())
	m, err := plugins.New(context.Background(), plugins.Config{Directory: directory, Approvals: map[string]string{"fixture": hex.EncodeToString(digest[:])}, Authorize: h.store.Authorize})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	assets := fstest.MapFS{"plugin-runtime.js": &fstest.MapFile{Data: []byte("var PipedPluginView={start:async()=>{}};")}}
	h.handler, err = httpserver.New(h.auth, httpserver.Config{Listen: "127.0.0.1:8080", Origin: h.origin, Plugins: m, Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	cookie := h.login(t, "admin", testPassword)
	expect(t, h.request("GET", "/api/plugins", nil, nil), 401)
	w := h.request("GET", "/api/plugins", nil, cookie)
	expect(t, w, 200)
	if !strings.Contains(w.Body.String(), "fixture") || strings.Contains(w.Body.String(), "<script>") {
		t.Fatal("invalid public plugin metadata")
	}
	path := "/api/plugins/fixture/views/main/custom"
	expect(t, h.request("GET", path, nil, nil), 401)
	documentRequest := func(path, destination string, requirements ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", h.origin+path, nil)
		r.AddCookie(cookie)
		if destination != "" {
			r.Header.Set("Sec-Fetch-Dest", destination)
		}
		for _, requirement := range requirements {
			r.Header.Add("Sec-Required-Connection-Allowlist", requirement)
		}
		result := httptest.NewRecorder()
		h.handler.ServeHTTP(result, r)
		return result
	}
	for _, test := range []struct {
		name         string
		destination  string
		requirements []string
	}{
		{"direct-navigation", "document", nil},
		{"fetch-with-no-browser-proof", "empty", []string{"()"}},
		{"missing-destination", "", []string{"()"}},
		{"top-level-with-policy", "document", []string{"()"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			denied := documentRequest(path, test.destination, test.requirements...)
			if denied.Code != http.StatusForbidden {
				t.Fatalf("request outside the renderer returned %d, expected 403", denied.Code)
			}
			if strings.Contains(denied.Body.String(), "<script>") || strings.Contains(denied.Body.String(), "PipedPlugin") {
				t.Fatal("plugin code delivered outside the renderer")
			}
			if denied.Header().Get("X-Frame-Options") != "DENY" || !strings.Contains(denied.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
				t.Fatal("network isolation rejection relaxed application protections")
			}
		})
	}
	for _, obsoletePolicy := range []string{"", "()", "(response-origin)", "none", "(); webrtc=allow"} {
		allowed := documentRequest(path, "iframe", obsoletePolicy)
		expect(t, allowed, 200)
		if strings.Contains(allowed.Body.String(), "<script>document.body") || strings.Contains(allowed.Header().Get("Content-Security-Policy"), "script-src 'unsafe-inline'") {
			t.Fatal("obsolete browser policy enabled executable package markup")
		}
	}
	w = documentRequest(path, "iframe")
	expect(t, w, 200)
	policy := w.Header().Get("Content-Security-Policy")
	for _, part := range []string{"sandbox allow-scripts;", "default-src 'none'", "connect-src 'none'", "form-action 'none'", "worker-src blob:", "script-src 'nonce-", "frame-ancestors " + h.origin} {
		if !strings.Contains(policy, part) {
			t.Fatalf("missing sandbox %q", policy)
		}
	}
	if w.Header().Get("Connection-Allowlist") != "" || w.Header().Get("X-DNS-Prefetch-Control") != "off" {
		t.Fatal("custom documents must not depend on experimental network enforcement")
	}
	if !strings.Contains(w.Body.String(), `\u003cscript\u003e`) || strings.Contains(w.Body.String(), "<script>document.body") {
		t.Fatal("package code was not encoded as inert worker input")
	}
	if policy == documentRequest(path, "iframe").Header().Get("Content-Security-Policy") {
		t.Fatal("renderer responses reused an executable script nonce")
	}
	for _, feature := range []string{"camera=()", "microphone=()", "geolocation=()", "clipboard-read=()", "clipboard-write=()"} {
		if !strings.Contains(w.Header().Get("Permissions-Policy"), feature) {
			t.Fatalf("direct custom document is missing permission restriction %q", feature)
		}
	}
	if strings.Contains(policy, "allow-same-origin") || w.Header().Get("X-Frame-Options") != "" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatal("unsafe custom document headers")
	}
	for _, secret := range []string{cookie.Value, "piped_dev_", "piped_key_"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("credentials delivered to frame")
		}
	}
	if !strings.Contains(w.Body.String(), "PipedPlugin") {
		t.Fatal("missing custom view bridge")
	}
	expect(t, documentRequest("/api/plugins/fixture/views/main/missing", "iframe", "()"), 404)
	expect(t, h.request("POST", "/api/plugins/fixture/actions/missing", map[string]any{"input": map[string]any{}}, cookie), 404)
	// Frame code cannot invoke even declared actions directly with its opaque origin.
	r := httptest.NewRequest("POST", h.origin+"/api/plugins/fixture/actions/missing", strings.NewReader(`{"input":{}}`))
	r.AddCookie(cookie)
	r.Header.Set("Origin", "null")
	r.Header.Set("X-Piped-Request", "1")
	r.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	expect(t, w, 403)
	_, token := h.createPersonalKey(t, cookie, store.ScopePluginsRead)
	expect(t, h.bearerRequest("GET", "/api/v1/plugins", token, nil, nil), 200)
	expect(t, h.bearerRequest("POST", "/api/v1/plugins/fixture/actions/missing", token, map[string]any{"input": map[string]any{}}, nil), 403)
	expect(t, h.bearerRequest("GET", path, token, nil, nil), 401)
	_, other := h.createPersonalKey(t, cookie, store.ScopeHostsRead)
	expect(t, h.bearerRequest("GET", "/api/v1/plugins", other, nil, nil), 403)
	if httpserver.DevelopmentBuild {
		user, err := h.store.UserByName(context.Background(), "admin")
		if err != nil {
			t.Fatal(err)
		}
		key, developmentToken, err := auth.NewAPIKey(user.User, "Fixture", []string{store.ScopePluginsRead}, 1e9*3600)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateLocalAPIKey(context.Background(), h.store, user, key, auth.TokenHash(developmentToken)); err != nil {
			t.Fatal(err)
		}
		expect(t, h.bearerRequest("GET", "/api/v1/plugins", developmentToken, nil, nil), 401)
	}
	// The application's own documents retain their stronger framing policy.
	w = h.request(http.MethodGet, "/api/health", nil, nil)
	if w.Header().Get("X-Frame-Options") != "DENY" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatal("application framing protections weakened")
	}
	for _, test := range []struct {
		assets fs.FS
		status int
	}{{nil, http.StatusServiceUnavailable}, {fstest.MapFS{}, http.StatusInternalServerError}} {
		h.handler, err = httpserver.New(h.auth, httpserver.Config{Listen: "127.0.0.1:8080", Origin: h.origin, Plugins: m, Assets: test.assets})
		if err != nil {
			t.Fatal(err)
		}
		unavailable := documentRequest(path, "iframe")
		expect(t, unavailable, test.status)
		if strings.Contains(unavailable.Body.String(), "<script") || unavailable.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatal("missing trusted renderer delivered executable markup or relaxed framing")
		}
	}
}
