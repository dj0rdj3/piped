package update

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDockerUpdaterResumesCommittedAppOnlyUpdatesBeforeOpeningAdmission(t *testing.T) {
	for _, scenario := range []string{"success", "decision unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			d, engine := companionFixture(t)
			d.options.Companion = ""
			preparePair(t, d)
			if err := d.commitContainerCheckpoint(context.Background(), "v1.0.1"); err != nil {
				t.Fatal(err)
			}
			if scenario == "decision unavailable" {
				engine.failure = "GET /containers/piped/json"
			}
			listener, err := net.Listen("unix", filepath.Join(privateDirectory(t), "engine.sock"))
			if err != nil {
				t.Fatal(err)
			}
			upstream := d.client.Transport
			server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.RequestURI = ""
				r.URL.Scheme, r.URL.Host = "http", "docker"
				response, err := upstream.RoundTrip(r)
				if err != nil {
					http.Error(w, "fixture transport failed", http.StatusServiceUnavailable)
					return
				}
				defer response.Body.Close()
				w.WriteHeader(response.StatusCode)
				io.Copy(w, response.Body)
			})}
			go func() { _ = server.Serve(listener) }()
			defer server.Close()
			options := d.options
			options.Socket = listener.Addr().String()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if scenario == "decision unavailable" {
				if err := DockerUpdater(ctx, options); err == nil || !strings.Contains(err.Error(), "finish committed container update") {
					t.Fatal("entrypoint hid an unavailable durable commit decision", err)
				}
				if _, err := os.Stat(d.pending); err != nil {
					t.Fatal("failed entrypoint recovery discarded its journal", err)
				}
				return
			}
			done := make(chan error, 1)
			go func() { done <- DockerUpdater(ctx, options) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			probe := NewClient(options.Directory, "v1.0.1").client
			if err := waitReady(ctx, func() bool {
				response, err := probe.Get("http://updater/unknown")
				if err != nil {
					return false
				}
				response.Body.Close()
				return response.StatusCode == http.StatusNotFound
			}); err != nil {
				t.Fatal("committed update did not resume its private agent", err)
			}
			if _, err := os.Stat(d.pending); !os.IsNotExist(err) {
				t.Fatal("completed update retained unfinished recovery authority", err)
			}
			if _, found := engine.current(oldContainerID); found {
				t.Fatal("resumed commit did not finish stopped-container cleanup")
			}
			app, found := engine.current("piped")
			if !found || app.ID != newContainerID || !app.State.Running || engine.checkpoint.Phase != "committed" {
				t.Fatal("resumed entrypoint reverted committed application state")
			}
		})
	}
}
