//go:build !development

package development

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"piped/internal/httpserver/response"
	"piped/internal/store"
)

func TestProductionStubCannotRegisterOrRecognizeDevelopmentAuthority(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	privileged := func(http.ResponseWriter, *http.Request, store.Actor) error {
		t.Error("production reached a development handler")
		return nil
	}
	Register(mux, Config{}, []response.Route{{Method: "GET", Path: "/me", Handler: privileged}}, privileged)
	for _, path := range []string{"/api/development/v1/me", "/api/development/v1/jobs", "/mcp"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("development route was registered in production: %s (%d)", path, w.Code)
		}
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/health", nil))
	if w.Code != http.StatusNoContent {
		t.Fatal("stub interfered with production routes")
	}
	for _, token := range []string{"", "Bearer piped_dev_fixture", "piped_dev_fixture", "Bearer piped_key_fixture", "Bearer unexpected"} {
		if KeyRequest(token) {
			t.Fatal("production recognized development authority")
		}
	}
}
