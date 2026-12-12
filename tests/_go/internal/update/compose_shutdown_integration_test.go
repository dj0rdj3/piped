package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"piped/internal/execution"
	"piped/internal/store"
)

// The real Compose stop uses the documented grace period. Only the copied
// fixture executable delays host persistence by two seconds and database close
// by twelve seconds to model a slow disk; lifecycle budgets stay unchanged.
func TestComposeStopDrainsActiveWorkBeforeSlowDatabaseClose(t *testing.T) {
	if os.Getenv("PIPED_UPDATE_COMPOSE_TESTS") != "1" {
		t.Skip("set PIPED_UPDATE_COMPOSE_TESTS=1 for isolated Compose shutdown checks")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	binary := buildReleaseFixture(t, "v1.0.0-update-test.1",
		releaseBuildOverride{path: "cmd/piped/main.go", before: "defer db.Close()", after: "defer func() { time.Sleep(12 * time.Second); db.Close() }()"},
		releaseBuildOverride{path: "internal/execution/persistence.go", before: "result := host.result\n\thost.run.mu.Unlock()", after: "result := host.result\n\thost.run.mu.Unlock()\n\ttime.Sleep(2 * time.Second)"})
	image := fmt.Sprintf("piped-compose-shutdown-%d:fixture", os.Getpid())
	buildDirectory := filepath.Dir(binary)
	if err := os.WriteFile(filepath.Join(buildDirectory, "Dockerfile"), []byte("FROM piped:local\nCOPY piped /usr/local/bin/piped\nENV PIPED_CONTAINER=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.CommandContext(ctx, "docker", "build", "--network=none", "--pull=false", "--tag", image, buildDirectory).CombinedOutput(); err != nil {
		t.Fatalf("build shutdown fixture: %v: %s", err, output)
	}
	t.Cleanup(func() {
		if output, err := exec.Command("docker", "image", "rm", image).CombinedOutput(); err != nil {
			t.Errorf("remove shutdown image: %v: %s", err, output)
		}
	})
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"documented grace", "old default kills before close"} {
		t.Run(scenario, func(t *testing.T) {
			project := composeDirectoryFixture(t)
			name := fmt.Sprintf("piped-shutdown-%d-%d", os.Getpid(), len(scenario))
			reservation, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			listen := reservation.Addr().String()
			if err := reservation.Close(); err != nil {
				t.Fatal(err)
			}
			directory, configuration, token := initializedDataFixture(t, listen, "http://"+listen)
			configuration = bytes.ReplaceAll(configuration, []byte("PIPED_DATA_DIRECTORY="+directory), []byte("PIPED_DATA_DIRECTORY=/var/lib/piped"))
			if err := os.WriteFile(filepath.Join(directory, ".env"), configuration, 0600); err != nil {
				t.Fatal(err)
			}
			uid, gid := os.Getuid(), os.Getgid()
			if uid == 0 {
				uid, gid = 65532, 65532
				if err := filepath.WalkDir(directory, func(path string, _ os.DirEntry, err error) error {
					if err != nil {
						return err
					}
					return os.Chown(path, uid, gid)
				}); err != nil {
					t.Fatal(err)
				}
			}
			canonical := exec.CommandContext(ctx, "docker", "compose", "--env-file", "/dev/null", "--project-directory", project, "--file", filepath.Join(root, "compose.yaml"), "config", "--format", "json")
			canonical.Dir = project
			canonical.Env = append(canonical.Environ(), "PIPED_IMAGE="+image, "PIPED_UID="+strconv.Itoa(uid), "PIPED_GID="+strconv.Itoa(gid), "PIPED_DOCKER_GID="+strconv.Itoa(gid))
			encoded, err := canonical.Output()
			if err != nil {
				t.Fatal("resolve canonical Compose configuration", err)
			}
			var manifest struct {
				Services map[string]map[string]any `json:"services"`
			}
			if err := json.Unmarshal(encoded, &manifest); err != nil {
				t.Fatal(err)
			}
			application := manifest.Services["piped"]
			if application == nil || application["stop_grace_period"] != "1m0s" {
				t.Fatal("documented Compose grace changed", application["stop_grace_period"])
			}
			application["container_name"] = name
			application["network_mode"] = "host" // Fixture SSH and HTTP bind only loopback.
			application["volumes"] = []any{map[string]any{"type": "bind", "source": directory, "target": "/var/lib/piped"}}
			delete(application, "ports")
			delete(application, "networks")
			if scenario != "documented grace" {
				application["stop_grace_period"] = "10s"
			}
			encoded, err = json.Marshal(map[string]any{"services": map[string]any{"piped": application}})
			if err != nil {
				t.Fatal(err)
			}
			composeFile := filepath.Join(project, "compose.yaml")
			if err := os.WriteFile(composeFile, encoded, 0600); err != nil {
				t.Fatal(err)
			}
			compose := func(arguments ...string) ([]byte, error) {
				command := exec.CommandContext(ctx, "docker", append([]string{"compose", "--env-file", "/dev/null", "--project-name", name, "--file", composeFile}, arguments...)...)
				command.Dir = project
				return command.CombinedOutput()
			}
			t.Cleanup(func() {
				if output, err := compose("down", "--timeout", "1"); err != nil {
					t.Errorf("remove shutdown fixture: %v: %s", err, output)
				}
			})
			sshAddress, authentications := shutdownSSHKeyFixture(t)
			if output, err := compose("up", "-d", "--no-build", "piped"); err != nil {
				t.Fatalf("start shutdown fixture: %v: %s", err, output)
			}
			if err := waitReady(ctx, func() bool { return Healthcheck(ctx, listen, "v1.0.0-update-test.1") == nil }); err != nil {
				t.Fatal(err)
			}
			request := func(method, path string, body any, expected int) []byte {
				t.Helper()
				data, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				r, err := http.NewRequestWithContext(ctx, method, "http://"+listen+path, bytes.NewReader(data))
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Origin", "http://"+listen)
				r.Header.Set("X-Piped-Request", "1")
				r.Header.Set("Content-Type", "application/json")
				r.AddCookie(&http.Cookie{Name: "piped_session", Value: token})
				response, err := healthClient().Do(r)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				data, err = io.ReadAll(io.LimitReader(response.Body, 1<<20))
				if err != nil || response.StatusCode != expected {
					t.Fatalf("fixture %s %s: %d: %s: %v", method, path, response.StatusCode, data, err)
				}
				return data
			}
			var host struct {
				Host store.Host `json:"host"`
			}
			if err := json.Unmarshal(request("POST", "/api/hosts", map[string]any{"name": "shutdown target", "address": "127.0.0.1", "port": sshAddress.Port, "username": "root", "password": "fixture-only-password", "tags": []string{}, "version": 0}, 201), &host); err != nil {
				t.Fatal(err)
			}
			var job struct {
				Job store.Job `json:"job"`
			}
			if err := json.Unmarshal(request("POST", "/api/jobs", map[string]any{"name": "shutdown job", "script": "printf should-not-run", "host_ids": []string{host.Host.ID}, "execution_mode": "sequential", "version": 0}, 201), &job); err != nil {
				t.Fatal(err)
			}
			var admitted struct {
				Run store.Run `json:"run"`
			}
			if err := json.Unmarshal(request("POST", "/api/jobs/"+job.Job.ID+"/run", map[string]any{"version": job.Job.Version, "request_id": "shutdown-fixture-admission"}, 201), &admitted); err != nil {
				t.Fatal(err)
			}
			var view execution.RunView
			if err := waitReady(ctx, func() bool {
				if err := json.Unmarshal(request("GET", "/api/runs/"+admitted.Run.ID, nil, 200), &view); err != nil {
					t.Fatal(err)
				}
				return len(view.HostKeys) == 1 && view.Run.FinishedAt == 0
			}); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			if output, err := compose("stop", "piped"); err != nil {
				t.Fatalf("stop shutdown fixture: %v: %s", err, output)
			}
			encoded, err = exec.CommandContext(ctx, "docker", "inspect", name).Output()
			if err != nil {
				t.Fatal(err)
			}
			var inspected []struct {
				State struct {
					ExitCode  int
					OOMKilled bool
				}
				Config struct{ StopTimeout int }
			}
			if err := json.Unmarshal(encoded, &inspected); err != nil || len(inspected) != 1 {
				t.Fatal("inspect stopped application", err)
			}
			state := inspected[0]
			if state.State.OOMKilled {
				t.Fatal("fixture was killed by memory pressure")
			}
			if scenario == "documented grace" {
				if state.State.ExitCode != 0 || state.Config.StopTimeout != 60 || time.Since(started) < 12*time.Second {
					t.Fatal("documented grace did not finish slow shutdown", state)
				}
			} else if state.State.ExitCode != 137 || state.Config.StopTimeout != 10 {
				t.Fatal("old default did not reproduce premature termination", state)
			}
			if output, err := compose("up", "-d", "--no-build", "piped"); err != nil {
				t.Fatalf("restart shutdown fixture: %v: %s", err, output)
			}
			if err := waitReady(ctx, func() bool { return Healthcheck(ctx, listen, "v1.0.0-update-test.1") == nil }); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(request("GET", "/api/runs/"+admitted.Run.ID, nil, 200), &view); err != nil {
				t.Fatal(err)
			}
			if view.Run.Status != "cancelled" || view.Run.FinishedAt == 0 || len(view.Run.Hosts) != 1 || view.Run.Hosts[0].Status != "cancelled" || view.Run.Hosts[0].Message != "Execution cancelled" || len(view.HostKeys) != 0 || authentications.Load() != 0 {
				t.Fatal("shutdown lost durable cancellation, replayed work or bypassed SSH trust", view, authentications.Load())
			}
		})
	}
}

func shutdownSSHKeyFixture(t *testing.T) (*net.TCPAddr, *atomic.Int32) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	var authentications atomic.Int32
	configuration := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
		authentications.Add(1)
		return nil, errors.New("fixture requires explicit host-key approval")
	}}
	configuration.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer connection.Close()
				if err := connection.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
					return
				}
				_, _, _, _ = ssh.NewServerConn(connection, configuration)
			}()
		}
	}()
	t.Cleanup(func() { listener.Close(); workers.Wait() })
	return listener.Addr().(*net.TCPAddr), &authentications
}
