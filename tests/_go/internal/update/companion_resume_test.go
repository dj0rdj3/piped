package update

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCompanionWorkerBootstrapAndRetryFailuresKeepOwnership(t *testing.T) {
	before := Version
	Version = "v1.0.0"
	t.Cleanup(func() { Version = before })
	for _, scenario := range []string{"lock-held", "cancel-bootstrap", "ready-write", "authorization-timeout", "committed-failure", "rollback-save"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch scenario {
			case "lock-held":
				lock, err := os.OpenFile(filepath.Join(filepath.Dir(d.pending), "handoff.lock"), os.O_CREATE|os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
					t.Fatal(err)
				}
			case "cancel-bootstrap", "ready-write", "authorization-timeout":
				d.journal.Companion.Phase = "prepared"
				d.journal.Companion.Authorized = false
				if err := d.saveJournal(); err != nil {
					t.Fatal(err)
				}
				if scenario == "ready-write" {
					if err := os.Mkdir(filepath.Join(filepath.Dir(d.pending), "worker-ready.json"), 0700); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "cancel-bootstrap" {
					base := d.client.Transport
					d.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
						response, err := base.RoundTrip(r)
						if r.URL.Path == "/v1.57/containers/"+d.workerName()+"/json" {
							cancel()
						}
						return response, err
					})
				}
				if scenario == "authorization-timeout" {
					go func() {
						for {
							if _, err := os.Stat(filepath.Join(filepath.Dir(d.pending), "worker-ready.json")); err == nil {
								cancel()
								return
							}
							select {
							case <-ctx.Done():
								return
							case <-time.After(5 * time.Millisecond):
							}
						}
					}()
				}
			case "committed-failure":
				d.journal.Companion.Phase = "committed"
				d.journal.Companion.Replacement = helperNewID
				if err := d.saveJournal(); err != nil {
					t.Fatal(err)
				}
			case "rollback-save":
				d.pending = filepath.Join(d.pending, "absent", "journal")
				e.failure = "GET /containers/" + helperOldID + "/json"
				if err := d.completeHandoff(ctx); err == nil {
					t.Fatal("failed recovery publication reported success")
				}
				return
			}
			if err := d.runHandoff(ctx); err == nil {
				t.Fatal("incomplete worker reported success", scenario)
			}
			if _, ok := e.current(helperWorkerID); !ok {
				t.Fatal("failed worker deleted recovery owner", scenario)
			}
		})
	}
}

func TestCompanionCommitRequiresBothHealthyServicesAndStableComposePin(t *testing.T) {
	for _, scenario := range []string{"app-health", "helper-health", "compose", "compose-edit"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			helperProbeFixture(t, d, e)
			if err := d.replaceCompanion(context.Background()); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "app-health":
				app := e.containers[newContainerID]
				app.State.Health.Status = "unhealthy"
				e.containers[newContainerID] = app
			case "helper-health":
				helper := e.containers[helperNewID]
				helper.State.StartedAt = time.Now().Format(time.RFC3339Nano)
				e.containers[helperNewID] = helper
			default:
				d.composeDirectory = composeDirectoryFixture(t)
				change := &composeChange{Project: "homelab", Service: "piped"}
				change.After = change.document(composeNewDigest)
				change.Rollback = change.document(composeOldDigest)
				d.journal.Compose = change
				body := change.After
				if scenario == "compose-edit" {
					body = change.Rollback
				}
				if err := os.WriteFile(filepath.Join(d.composeDirectory, composeOverrideName), body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
			defer cancel()
			err := d.commitHandoff(ctx)
			if scenario == "compose" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("unready pair committed", scenario)
			}
			if _, ok := e.current(oldContainerID); !ok {
				t.Fatal("failed commitment removed app backup")
			}
		})
	}
}

func TestCompanionUpdaterEntrypointResumesAndRejectsInvalidRecovery(t *testing.T) {
	before := Version
	Version = "v1.0.0"
	t.Cleanup(func() { Version = before })
	for _, scenario := range []string{"handoff", "inspect", "invalid-journal", "completion-invalid", "without-journal", "follow", "prepared"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := authorizedHandoffFixture(t)
			listener, err := net.Listen("unix", filepath.Join(privateDirectory(t), "engine.sock"))
			if err != nil {
				t.Fatal(err)
			}
			upstream := d.client.Transport
			server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.RequestURI = ""
				r.URL.Scheme = "http"
				r.URL.Host = "docker"
				response, err := upstream.RoundTrip(r)
				if err != nil {
					http.Error(w, "fixture transport failed", 500)
					return
				}
				defer response.Body.Close()
				w.WriteHeader(response.StatusCode)
				_, _ = io.Copy(w, response.Body)
			})}

			go func() { _ = server.Serve(listener) }()
			t.Cleanup(func() { _ = server.Close() })
			options := d.options
			options.Socket = listener.Addr().String()
			options.Handoff = ""
			switch scenario {
			case "handoff":
				options.Handoff = d.journal.Nonce
				e.failure = "GET /containers/" + d.workerName() + "/json"
			case "inspect":
				e.failure = "GET /containers/piped-updater/json"
			case "invalid-journal":
				d.journal.Companion.Name = "foreign"
				if err := d.saveJournal(); err != nil {
					t.Fatal(err)
				}
			case "prepared":
				d.journal.Companion.Authorized = false
				d.journal.Companion.Phase = "prepared"
				if err := d.saveJournal(); err != nil {
					t.Fatal(err)
				}
			case "completion-invalid", "without-journal":
				if err := os.Remove(d.pending); err != nil {
					t.Fatal(err)
				}
				if scenario == "completion-invalid" {
					if err := os.WriteFile(filepath.Join(filepath.Dir(d.pending), "result.json"), []byte("{"), 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					delete(e.containers, helperWorkerID)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if scenario == "handoff" || scenario == "inspect" || scenario == "invalid-journal" || scenario == "completion-invalid" {
				err := DockerUpdater(ctx, options)
				if err == nil {
					t.Fatal("unsafe entrypoint recovery accepted", scenario)
				}
				if scenario == "completion-invalid" && !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatal("completion receipt validation was not reached", err)
				}
				return
			}
			done := make(chan error, 1)
			go func() { done <- DockerUpdater(ctx, options) }()
			probe := NewClient(options.Directory, "v1.0.1").client
			if err := waitReady(ctx, func() bool {
				r, err := probe.Get("http://updater/unknown")
				if err != nil {
					return false
				}
				defer r.Body.Close()
				return r.StatusCode == 404
			}); err != nil {
				t.Fatal("recovered agent did not start", err)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if scenario == "prepared" {
				if _, err := os.Stat(d.pending); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("unpublished handoff did not restore pair", err)
				}
			}
		})
	}
}

func TestCompanionCommittedCleanupRetriesWithoutRollback(t *testing.T) {
	d, e := authorizedHandoffFixture(t)
	helperProbeFixture(t, d, e)
	e.failure = "DELETE /containers/" + oldContainerID
	if err := d.completeHandoff(context.Background()); err == nil {
		t.Fatal("failed cleanup reported success")
	}
	if d.journal.Companion.Phase != "committed" {
		t.Fatal("cleanup failure lost commitment")
	}
	app, _ := e.current("piped")
	helper, _ := e.current("piped-updater")
	if app.ID != newContainerID || helper.ID != helperNewID {
		t.Fatal("committed update rolled back")
	}
	e.failure = ""
	if err := d.completeHandoff(context.Background()); err != nil {
		t.Fatal("committed cleanup did not resume", err)
	}
}

func TestCompanionRollbackRequiresRestoredHelperReadiness(t *testing.T) {
	d, e := authorizedHandoffFixture(t)
	helperProbeFixture(t, d, e)
	d.journal.Companion.OldVersion = "v0.9.0"
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if err := d.rollbackHandoff(ctx, true); err == nil {
		t.Fatal("rollback completed without the expected helper")
	}
	if _, err := os.Stat(d.pending); err != nil {
		t.Fatal("incomplete rollback lost recovery intent", err)
	}
}

func TestCompanionComposeRollbackRecordsEachInstalledImage(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "different-helper-release", true: "helper-image-inspection-failed"}[fail], func(t *testing.T) {
			d, e := companionFixture(t)
			d.composeDirectory = composeDirectoryFixture(t)
			old := composeContainerFixture(t, d.composeDirectory)
			d.journal.Companion = &companionChange{OldImage: imageID}
			if fail {
				e.failure = "GET /images/" + imageID + "/json"
			}
			err := d.prepareCompose(context.Background(), old)
			if fail {
				if err == nil {
					t.Fatal("unverified helper rollback image accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var pin struct {
				Services map[string]struct{ Image string }
			}
			if err := json.Unmarshal(d.journal.Compose.Rollback, &pin); err != nil {
				t.Fatal(err)
			}
			if pin.Services["piped"].Image != composeOldDigest || pin.Services["piped-updater"].Image != composeNewDigest {
				t.Fatal("rollback lost independently installed images", pin)
			}
		})
	}
}
