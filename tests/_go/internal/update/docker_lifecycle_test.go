package update

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func privateDirectory(t *testing.T) string {
	t.Helper()
	directory, err := os.MkdirTemp("/tmp", "pupd-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(directory); err != nil {
			t.Error(err)
		}
	})
	return directory
}

func TestDockerUpdaterStartupRecoveryAndPrivateState(t *testing.T) {
	for _, scenario := range []string{"running", "recover", "malformed-journal", "invalid-journal", "invalid-nonce", "unreadable-journal", "candidate-cleanup", "recovery-failed", "engine-offline", "engine-redirect"} {
		t.Run(scenario, func(t *testing.T) {
			directory, state := privateDirectory(t), privateDirectory(t)
			journal := filepath.Join(state, "update.json")
			switch scenario {
			case "malformed-journal":
				if err := os.WriteFile(journal, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "invalid-journal":
				if err := os.WriteFile(journal, []byte(`{"old":"unrelated","nonce":"x"}`), 0600); err != nil {
					t.Fatal(err)
				}
			case "invalid-nonce":
				if err := os.WriteFile(journal, []byte(`{"old":"`+oldContainerID+`","nonce":"../../wrong-container?force=true!"}`), 0600); err != nil {
					t.Fatal(err)
				}
			case "unreadable-journal":
				if err := os.Mkdir(journal, 0700); err != nil {
					t.Fatal(err)
				}
			case "recover", "candidate-cleanup", "recovery-failed":
				data, err := json.Marshal(dockerJournal{Old: oldContainerID, Nonce: strings.Repeat("1", 32)})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(journal, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			socket := filepath.Join(privateDirectory(t), "engine.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			requests := make(chan string, 32)
			server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.Method + " " + r.URL.Path
				path := strings.TrimPrefix(r.URL.Path, "/v1.57")
				switch {
				case path == "/version":
					if scenario == "engine-offline" {
						w.WriteHeader(503)
						return
					}
					if scenario == "engine-redirect" {
						http.Redirect(w, r, "http://foreign/version", 302)
						return
					}
					_, _ = w.Write([]byte(`{"ApiVersion":"1.57"}`))
				case strings.HasPrefix(path, "/containers/piped-update-check-"):
					if scenario == "candidate-cleanup" {
						w.WriteHeader(500)
					} else {
						w.WriteHeader(404)
					}
				case strings.HasSuffix(path, "/json"):
					if scenario == "recovery-failed" {
						w.WriteHeader(404)
						return
					}
					if err := json.NewEncoder(w).Encode(containerFixture(t, oldContainerID, "piped", "", true)); err != nil {
						t.Error(err)
					}
				case path == "/containers/piped/archive":
					_, _ = w.Write([]byte(archiveMetadata(t, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)})))
				default:
					t.Errorf("unexpected recovery request: %s", path)
					w.WriteHeader(500)
				}
			})}
			go func() { _ = server.Serve(listener) }()
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- DockerUpdater(ctx, DockerOptions{Container: "piped", Directory: directory, StateDirectory: state, Socket: socket, ComposeDirectory: ""})
			}()
			if scenario == "running" || scenario == "recover" {
				probe := NewClient(directory, "development").client
				bounded, stop := context.WithTimeout(context.Background(), 3*time.Second)
				defer stop()
				if err := waitReady(bounded, func() bool {
					r, err := probe.Get("http://updater/unknown")
					if err != nil {
						return false
					}
					defer r.Body.Close()
					return r.StatusCode == 404
				}); err != nil {
					t.Fatal("agent did not start", err)
				}
				cancel()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if scenario == "recover" {
					if _, err := os.Stat(journal); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("journal was not recovered", err)
					}
				}
			} else {
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("unsafe recovery accepted")
					}
				case <-time.After(3 * time.Second):
					t.Fatal("recovery did not fail promptly")
				}
			}
			if len(requests) == 0 {
				t.Fatal("fixture never reached the Docker engine")
			}
		})
	}
	state := privateDirectory(t)
	if err := DockerUpdater(context.Background(), DockerOptions{Container: "piped", Directory: privateDirectory(t), StateDirectory: filepath.Join(state, "parent-file", "child"), Socket: "/tmp/missing.sock", ComposeDirectory: ""}); err == nil {
		t.Fatal("expected missing engine failure")
	}
	file := filepath.Join(state, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := DockerUpdater(context.Background(), DockerOptions{Container: "piped", Directory: privateDirectory(t), StateDirectory: file, Socket: "/tmp/missing.sock", ComposeDirectory: ""}); err == nil {
		t.Fatal("file accepted as recovery directory")
	}
	if err := os.Chmod(state, 0755); err != nil {
		t.Fatal(err)
	}
	if err := DockerUpdater(context.Background(), DockerOptions{Container: "piped", Directory: privateDirectory(t), StateDirectory: state, Socket: "/tmp/missing.sock", ComposeDirectory: ""}); err == nil {
		t.Fatal("public recovery directory accepted")
	}
}

func TestDockerReplacementAndCommitFailuresRetainRecovery(t *testing.T) {
	for _, scenario := range []string{"disconnect", "rename", "labels", "null-labels", "no-labels", "unrelated-old", "invalid-recovery-labels", "unhealthy", "commit", "cleanup"} {
		t.Run(scenario, func(t *testing.T) {
			d := dockerFixture(t, func(r *http.Request) (int, string) {
				if scenario == "disconnect" && strings.HasSuffix(r.URL.Path, "/disconnect") {
					return 500, "failed"
				}
				if scenario == "rename" && strings.HasSuffix(r.URL.Path, "/rename") {
					return 500, "failed"
				}
				if strings.HasSuffix(r.URL.Path, "/json") {
					info := containerFixture(t, oldContainerID, "piped-previous-aaaaaaaaaaaa", "", false)
					if scenario == "unrelated-old" {
						info.Name = "/someone-else"
					}
					if strings.Contains(r.URL.Path, "/containers/piped/") {
						info = containerFixture(t, newContainerID, "piped", "", true)
						if scenario == "invalid-recovery-labels" {
							info.Config["Labels"] = json.RawMessage(`[]`)
						}
					}
					return 200, encodeFixture(t, info)
				}
				if scenario == "cleanup" && r.Method == "DELETE" {
					return 500, "cleanup failed"
				}
				return 200, `{}`
			})
			d.old = containerFixture(t, oldContainerID, "piped", "", true)
			d.image = imageID
			d.journal = dockerJournal{Old: oldContainerID, Nonce: strings.Repeat("1", 32), Networks: networkEndpoints(d.old)}
			if scenario == "labels" {
				d.old.Config["Labels"] = json.RawMessage(`[]`)
			}
			if scenario == "null-labels" {
				d.old.Config["Labels"] = json.RawMessage(`null`)
			}
			if scenario == "no-labels" {
				delete(d.old.Config, "Labels")
				d.journal.Networks = map[string]map[string]json.RawMessage{"host": {}, "none": {}}
			}
			if err := os.WriteFile(d.pending, []byte("pending"), 0600); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "unrelated-old", "invalid-recovery-labels":
				if err := d.Rollback(context.Background()); err == nil {
					t.Fatal("unrelated recovery permitted")
				}
			case "unhealthy":
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				if err := d.Healthy(ctx, "v1.0.1"); err == nil {
					t.Fatal("unhealthy replacement committed")
				}
			case "commit":
				if err := os.Remove(d.pending); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(d.pending, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(d.pending, "keep"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				if err := d.Healthy(context.Background(), "v1.0.1"); err == nil {
					t.Fatal("failed journal commit ignored")
				}
			case "cleanup":
				if err := d.Healthy(context.Background(), "v1.0.1"); err != nil {
					t.Fatal("post-commit cleanup incorrectly triggered rollback", err)
				}
			default:
				err := d.Replace(context.Background())
				if scenario == "null-labels" || scenario == "no-labels" {
					if err != nil {
						t.Fatal(err)
					}
				} else if err == nil {
					t.Fatal("failed replacement ignored")
				}
			}
		})
	}
}
