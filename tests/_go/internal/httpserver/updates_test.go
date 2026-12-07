package httpserver

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"piped/internal/auth"
	"piped/internal/httpserver/response"
	"piped/internal/store"
	"piped/internal/update"
)

func TestUpdateRoutesRequireSessionsOriginAndFreshAuthority(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "data", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := auth.New(db)
	if _, err := a.InitAdmin(ctx, "admin", "fixture-update-password"); err != nil {
		t.Fatal(err)
	}
	_, token, err := a.Login(ctx, "admin", "fixture-update-password")
	if err != nil {
		t.Fatal(err)
	}
	actor, err := a.Resolve(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp("/tmp", "pupd-http-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	listener, err := net.Listen("unix", filepath.Join(directory, ".piped-update.sock"))
	if err != nil {
		t.Fatal(err)
	}
	writes := make(chan string, 8)
	var malformed atomic.Bool
	agent := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /status":
			if malformed.Load() {
				_, _ = w.Write([]byte("private broken JSON"))
				return
			}
			if err := json.NewEncoder(w).Encode(update.Status{Current: "v1.0.0", Available: update.Release{Version: "v1.0.1"}, Managed: true, Phase: "idle"}); err != nil {
				t.Error(err)
			}
		case "POST /start":
			var request struct {
				Version string `json:"version"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			writes <- request.Version
			w.WriteHeader(202)
		default:
			t.Errorf("unexpected updater operation: %s", r.URL)
			w.WriteHeader(500)
		}
	})}
	go func() { _ = agent.Serve(listener) }()
	defer agent.Close()
	client := update.NewClient(directory, "development")
	handler, err := New(a, Config{Listen: "127.0.0.1:8080", Origin: "http://127.0.0.1:8080", Assets: fstest.MapFS{"index.html": {Data: []byte("Piped")}}, Updates: client})
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string, cookie, header bool, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if cookie {
			r.AddCookie(&http.Cookie{Name: "piped_session", Value: token})
		}
		if header {
			r.Header.Set("X-Piped-Request", "1")
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, method := range []string{"GET", "POST"} {
		w := request(method, "/api/update", `{"version":"v1.0.1"}`, false, true, "")
		if w.Code != 401 {
			t.Fatal("unauthenticated replacement permitted", method, w.Code)
		}
	}
	for _, scenario := range []struct {
		header bool
		origin string
	}{{false, ""}, {true, "https://foreign.example"}} {
		w := request("POST", "/api/update", `{"version":"v1.0.1"}`, true, scenario.header, scenario.origin)
		if w.Code != 403 {
			t.Fatal("cross-origin replacement permitted", w.Code)
		}
	}
	w := request("GET", "/api/update", "", true, true, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"current":"v1.0.0"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request("POST", "/api/update", `{"version":"v1.0.1","url":"https://foreign.example"}`, true, true, "")
	if w.Code != 400 {
		t.Fatal("arbitrary updater inputs accepted", w.Code)
	}
	w = request("POST", "/api/update", `{"version":"v1.0.1"}`, true, true, "")
	if w.Code != 202 || !strings.Contains(w.Body.String(), `"accepted":true`) {
		t.Fatal("update acknowledgement missing", w.Code, w.Body.String())
	}
	if len(writes) != 1 || <-writes != "v1.0.1" {
		t.Fatal("update request duplicated or changed")
	}
	for _, prefix := range []string{"piped_key_", "piped_dev_"} {
		r := httptest.NewRequest("POST", "http://127.0.0.1:8080/api/update", strings.NewReader(`{"version":"v1.0.1"}`))
		r.Header.Set("Authorization", "Bearer "+prefix+strings.Repeat("x", 43))
		r.Header.Set("X-Piped-Request", "1")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatal("bearer key reached replacement", w.Code)
		}
	}
	w = request("GET", "/api/v1/update", "", true, true, "")
	if w.Code != 404 {
		t.Fatal("software replacement leaked into personal-key API", w.Code)
	}
	malformed.Store(true)
	w = request("GET", "/api/update", "", true, true, "")
	if w.Code != 503 || strings.Contains(w.Body.String(), "private") {
		t.Fatal("status failure disclosed private context", w.Code, w.Body.String())
	}
	if err := agent.Close(); err != nil {
		t.Fatal(err)
	}
	w = request("POST", "/api/update", `{"version":"v1.0.1"}`, true, true, "")
	if w.Code != 409 {
		t.Fatal("offline updater acknowledged update", w.Code)
	}
	if err := db.DeleteSession(ctx, auth.TokenHash(token)); err != nil {
		t.Fatal(err)
	}
	server := &Server{auth: a, config: Config{Updates: client}}
	for _, fn := range []response.Endpoint{server.updateStatus, server.startUpdate} {
		r := httptest.NewRequest("POST", "/api/update", strings.NewReader(`{"version":"v1.0.1"}`))
		r.Header.Set("Content-Type", "application/json")
		err := fn(httptest.NewRecorder(), r, actor)
		if err == nil || response.PublicError(err).Status != 401 {
			t.Fatal("revoked authority used captured actor", err)
		}
	}
}
