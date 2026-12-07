package update

import (
	"context"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"piped/web"
)

// This isolated preview serves the real production assets with disposable API
// responses. It never reads a deployment configuration, key, or database.
func TestUpdateBrowserPreview(t *testing.T) {
	if os.Getenv("PIPED_UPDATE_BROWSER_PREVIEW") != "1" {
		t.Skip("set PIPED_UPDATE_BROWSER_PREVIEW=1 for the local update UI preview")
	}
	assets, err := web.Assets()
	if err != nil {
		t.Fatal(err)
	}
	index, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	var mu sync.Mutex
	var started time.Time
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, value any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Error(err)
		}
	}
	mux.HandleFunc("GET /api/auth/me", func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{"user": map[string]any{"id": 1, "username": "update-preview"}, "updates": true})
	})
	mux.HandleFunc("GET /api/jobs", func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{"jobs": []any{}, "page": map[string]int{"total": 0, "matched": 0}})
	})
	mux.HandleFunc("GET /api/hosts", func(w http.ResponseWriter, _ *http.Request) { write(w, map[string]any{"hosts": []any{}}) })
	mux.HandleFunc("GET /api/runtime", func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{"ready": true, "active_runs": 0, "active_scripts": 0, "pending_results": 0})
	})
	mux.HandleFunc("GET /api/update", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		status := Status{Current: "v1.0.0-beta5", Available: Release{Version: "v1.0.0-beta6"}, Managed: true, Phase: "idle"}
		if !started.IsZero() {
			elapsed := time.Since(started)
			switch {
			case elapsed < time.Second:
				status.Phase = "downloading"
				status.Message = "Downloading and verifying the update."
			case elapsed < 3*time.Second:
				http.Error(w, "Restarting Piped.", 503)
				return
			case elapsed < 6*time.Second:
				status.Phase = "checking"
				status.Message = "Waiting for the updated server to become ready."
			default:
				status.Phase = "complete"
				status.Current = "v1.0.0-beta6"
				status.Available = Release{}
				status.Message = "Piped was updated successfully."
			}
		}
		write(w, status)
	})
	mux.HandleFunc("POST /api/update", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Version string `json:"version"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input); err != nil || input.Version != "v1.0.0-beta6" {
			http.Error(w, "Invalid preview update.", 400)
			return
		}
		mu.Lock()
		started = time.Now()
		mu.Unlock()
		w.WriteHeader(202)
		write(w, map[string]bool{"accepted": true})
	})
	mux.HandleFunc("POST /fixture/close", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204); cancel() })
	files := http.FileServer(http.FS(assets))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.Error(w, "Unknown fixture API route.", 404)
			return
		}
		if _, err := fs.Stat(assets, strings.TrimPrefix(r.URL.Path, "/")); err == nil {
			files.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(index)
	})
	listener, err := net.Listen("tcp", "127.0.0.1:9097")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	t.Log("Update preview: http://127.0.0.1:9097/jobs")
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		t.Fatal(err)
	}
}
