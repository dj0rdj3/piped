package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Registry responses are mapped only to locally built, disposable images. All
// container, network, health, auth and Compose reconciliation operations use the
// real local Engine. No fixture is pushed to an external registry.
func TestComposeUIUpdateAndRollbackSurviveRealReconciliation(t *testing.T) {
	if os.Getenv("PIPED_UPDATE_COMPOSE_TESTS") != "1" {
		t.Skip("set PIPED_UPDATE_COMPOSE_TESTS=1 for isolated Compose update checks")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	engine := &dockerDeployment{client: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
	}}}}
	if err := engine.negotiate(ctx); err != nil {
		t.Fatal(err)
	}
	images := []string{fmt.Sprintf("piped-compose-update-%d:old", os.Getpid()), fmt.Sprintf("piped-compose-update-%d:new", os.Getpid())}
	ids := make([]string, 2)
	for index, version := range []string{"v1.0.0-update-test.1", "v1.0.0-update-test.2"} {
		binary := buildReleaseFixture(t, version)
		directory := filepath.Dir(binary)
		metadata, err := binaryMetadata(ctx, binary)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(metadata)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "piped-version.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		dockerfile := "FROM piped:local\nCOPY piped /usr/local/bin/piped\nCOPY piped-version.json /.piped-version.json\nENV PIPED_CONTAINER=1\nHEALTHCHECK --interval=1s --timeout=3s --retries=5 CMD [\"/usr/local/bin/piped\", \"healthcheck\"]\n"
		if err := os.WriteFile(filepath.Join(directory, "Dockerfile"), []byte(dockerfile), 0600); err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(ctx, "docker", "build", "--network=none", "--pull=false", "--tag", images[index], directory)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("build Compose fixture: %v: %s", err, output)
		}
		image := images[index]
		t.Cleanup(func() {
			if output, err := exec.Command("docker", "image", "rm", image).CombinedOutput(); err != nil {
				t.Errorf("remove Compose fixture image: %v: %s", err, output)
			}
		})
		data, err = engine.request(ctx, "GET", "/images/"+image+"/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		var inspected struct{ ID string }
		if err := json.Unmarshal(data, &inspected); err != nil {
			t.Fatal(err)
		}
		ids[index] = inspected.ID
	}
	for _, scenario := range []string{"success", "rollback"} {
		t.Run(scenario, func(t *testing.T) {
			project := composeDirectoryFixture(t)
			name := fmt.Sprintf("piped-compose-update-%d-%s", os.Getpid(), scenario)
			directory, _, token := initializedDataFixture(t, "0.0.0.0:8080", "https://piped.fixture")
			configuration := filepath.Join(directory, ".env")
			original, err := os.ReadFile(configuration)
			if err != nil {
				t.Fatal(err)
			}
			original = bytes.ReplaceAll(original, []byte("PIPED_DATA_DIRECTORY="+directory), []byte("PIPED_DATA_DIRECTORY=/var/lib/piped"))
			if err := os.WriteFile(configuration, original, 0600); err != nil {
				t.Fatal(err)
			}
			original, oldPlugins, newPlugins := installOfficialFixture(t, directory, "/var/lib/piped", original)
			uid, gid := os.Getuid(), os.Getgid()
			if uid == 0 {
				uid, gid = 65532, 65532
				if err := filepath.WalkDir(directory, func(path string, _ os.DirEntry, walkErr error) error {
					if walkErr != nil {
						return walkErr
					}
					return os.Chown(path, uid, gid)
				}); err != nil {
					t.Fatal(err)
				}
			}
			manifest := map[string]any{"services": map[string]any{
				"piped": map[string]any{
					"image": images[0], "container_name": name, "user": fmt.Sprintf("%d:%d", uid, gid),
					"labels":  map[string]string{"io.piped.compose.updates": "true"},
					"volumes": []string{directory + ":/var/lib/piped"},
					"ports":   []string{"127.0.0.1:" + loopbackFixturePort(t) + ":8080"}, "cap_drop": []string{"ALL"},
					"security_opt": []string{"no-new-privileges:true"}, "restart": "unless-stopped",
				},
				// The Go coordinator below represents this companion. Keep its image
				// in the real manifest so both generated desired pins are resolved.
				"piped-updater": map[string]any{"image": images[0], "profiles": []string{"fixture-companion"}},
			}}
			encoded, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			basePath := filepath.Join(project, "compose.yaml")
			if err := os.WriteFile(basePath, encoded, 0600); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(project, ".piped-updater-state")
			if err := os.Mkdir(state, 0700); err != nil {
				t.Fatal(err)
			}
			proxyPath := filepath.Join(privateDirectory(t), "engine.sock")
			listener, err := net.Listen("unix", proxyPath)
			if err != nil {
				t.Fatal(err)
			}
			pullAllowed := make(chan struct{})
			var failed atomic.Bool
			registry := composeRegistryFixture(t, engine.client.Transport, images, ids, name, scenario, &failed, pullAllowed)
			proxy := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				request := r.Clone(r.Context())
				request.RequestURI = ""
				request.URL.Scheme, request.URL.Host = "http", "docker"
				response, err := registry.RoundTrip(request)
				if err != nil {
					http.Error(w, "fixture engine unavailable", 502)
					return
				}
				defer response.Body.Close()
				for key, values := range response.Header {
					w.Header()[key] = values
				}
				w.WriteHeader(response.StatusCode)
				_, _ = io.Copy(w, response.Body)
			})}
			go func() { _ = proxy.Serve(listener) }()
			defer proxy.Close()
			compose := func(args ...string) []byte {
				t.Helper()
				arguments := append([]string{"--host", "unix://" + proxyPath, "compose", "--env-file", "/dev/null", "--project-name", name}, args...)
				command := exec.CommandContext(ctx, "docker", arguments...)
				command.Dir = project
				for _, entry := range os.Environ() {
					key, _, _ := strings.Cut(entry, "=")
					if !strings.HasPrefix(key, "DOCKER_") && !strings.HasPrefix(key, "COMPOSE_") {
						command.Env = append(command.Env, entry)
					}
				}
				output, err := command.CombinedOutput()
				if err != nil {
					t.Fatalf("Compose %v failed: %v: %s", args, err, output)
				}
				return output
			}
			t.Cleanup(func() {
				cleanup, stop := context.WithTimeout(context.Background(), 20*time.Second)
				defer stop()
				remove := func(path string) {
					_, err := engine.request(cleanup, "DELETE", path, nil)
					var status engineError
					if err != nil && (!errors.As(err, &status) || status != 404) {
						t.Error("remove owned Compose fixture resource", path, err)
					}
				}
				remove("/containers/" + name + "?force=true&v=true")
				data, err := engine.request(cleanup, "GET", "/containers/json?all=true", nil)
				if err != nil {
					t.Error("inspect retained fixture containers", err)
				}
				var containers []struct {
					ID     string
					Labels map[string]string
				}
				if json.Unmarshal(data, &containers) == nil {
					for _, container := range containers {
						if container.Labels["com.docker.compose.project"] == name {
							remove("/containers/" + container.ID + "?force=true&v=true")
						}
					}
				}
				remove("/networks/" + name + "_default")
			})
			compose("up", "-d", "piped")
			d := &dockerDeployment{name: name, pending: filepath.Join(state, "update.json"), composeDirectory: project, apiVersion: engine.apiVersion, client: &http.Client{Transport: registry, Timeout: 30 * time.Second}}
			if err := d.waitHealthy(ctx, 30*time.Second); err != nil {
				t.Fatal(err)
			}
			agent := newAgent(d, directory)
			agent.download = officialHTTP(t, oldPlugins, newPlugins)
			metadata, err := d.Current(ctx)
			if err != nil {
				t.Fatal(err)
			}
			signAgentFixturesWithSchema(t, agent, metadata.Schema, "v1.0.0-update-test.1", "v1.0.0-update-test.2")
			agent.checker.client = fixtureHTTP(t, func(r *http.Request) (int, string) {
				return 200, `[{"tag_name":"v1.0.0-update-test.2","prerelease":true}]`
			})
			agentContext, stopAgent := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- agent.serveTarget(agentContext, directory, func() error { return nil }) }()
			defer func() { stopAgent(); <-done }()
			if err := waitReady(ctx, func() bool {
				if _, err := os.Stat(socketPath(directory)); err != nil {
					return false
				}
				return os.Chown(socketPath(directory), uid, gid) == nil
			}); err != nil {
				t.Fatal(err)
			}
			port := strings.TrimSpace(string(compose("port", "piped", "8080")))
			request := func(method, origin string, header, cookie bool, body string) int {
				t.Helper()
				req, err := http.NewRequestWithContext(ctx, method, "http://"+port+"/api/update", strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Host = "0.0.0.0:8080"
				req.Header.Set("Origin", origin)
				req.Header.Set("Content-Type", "application/json")
				if header {
					req.Header.Set("X-Piped-Request", "1")
				}
				if cookie {
					req.AddCookie(&http.Cookie{Name: "__Host-piped_session", Value: token})
				}
				response, err := healthClient().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				_, _ = io.Copy(io.Discard, response.Body)
				return response.StatusCode
			}
			if status := request("GET", "https://piped.fixture", true, true, ""); status != 200 {
				t.Fatal("authenticated Compose update status unavailable", status)
			}
			for _, denied := range []struct {
				origin string
				header bool
				cookie bool
			}{{"https://evil.invalid", true, true}, {"https://piped.fixture", false, true}, {"https://piped.fixture", true, false}} {
				if status := request("POST", denied.origin, denied.header, denied.cookie, `{"version":"v1.0.0-update-test.2"}`); status != 401 && status != 403 {
					t.Fatal("unauthorized Compose replacement was admitted", status)
				}
			}
			if status := request("POST", "https://piped.fixture", true, true, `{"version":"v1.0.0-update-test.2"}`); status != 202 {
				t.Fatal("UI update was not admitted", status)
			}
			close(pullAllowed)
			if err := waitReady(ctx, func() bool {
				phase := agent.snapshot().Phase
				return phase == "complete" || phase == "rolled_back" || phase == "failed"
			}); err != nil {
				t.Fatal(err)
			}
			expected, expectedImage := "v1.0.0-update-test.2", ids[1]
			if scenario == "rollback" {
				expected, expectedImage = "v1.0.0-update-test.1", ids[0]
				if agent.snapshot().Phase != "rolled_back" || !failed.Load() {
					t.Fatal("controlled failed update did not restore the previous version", agent.snapshot())
				}
			} else if agent.snapshot().Phase != "complete" {
				t.Fatal("UI Compose update failed", agent.snapshot())
			}
			reconciledID := ""
			for pass := 0; pass < 2; pass++ {
				compose("up", "-d", "piped")
				if err := d.waitHealthy(ctx, 30*time.Second); err != nil {
					t.Fatal(err)
				}
				metadata, err := d.Current(ctx)
				if err != nil || metadata.Version != expected {
					t.Fatal("Compose reconciliation changed the selected release", metadata, err)
				}
				actual, err := d.inspect(ctx, name)
				if err != nil || actual.Image != expectedImage || string(actual.Config["User"]) != fmt.Sprintf(`"%d:%d"`, uid, gid) {
					t.Fatal("Compose lost the selected immutable image or non-root user", err)
				}
				if pass == 1 && actual.ID != reconciledID {
					t.Fatal("repeated Compose up needlessly recreated the already reconciled application")
				}
				reconciledID = actual.ID
			}
			retained, err := os.ReadFile(configuration)
			if err != nil || !bytes.Equal(retained, original) {
				t.Fatal("UI update changed configuration or the deployment key", err)
			}
			retainedBase, err := os.ReadFile(basePath)
			if err != nil || !bytes.Equal(retainedBase, encoded) {
				t.Fatal("UI update rewrote the operator's base manifest", err)
			}
		})
	}
}

func composeRegistryFixture(t *testing.T, engine http.RoundTripper, images, ids []string, container, scenario string, failed *atomic.Bool, pullAllowed <-chan struct{}) http.RoundTripper {
	t.Helper()
	pins := []string{composeOldDigest, composeNewDigest, imageRepository + "@sha256:" + strings.Repeat("3", 64)}
	if len(images) < 2 || len(images) > len(pins) || len(ids) != len(images) {
		t.Fatal("invalid fixture image inventory")
	}
	return transportFunc(func(request *http.Request) (*http.Response, error) {
		path := request.URL.Path
		if strings.HasSuffix(path, "/images/create") {
			known := false
			for index := 1; index < len(images); index++ {
				known = known || request.URL.Query().Get("fromImage") == pins[index]
			}
			if !known {
				t.Error("unexpected external image pull", request.URL.Query().Get("fromImage"))
				return nil, errors.New("unrecognized fixture image")
			}
			select {
			case <-request.Context().Done():
				return nil, request.Context().Err()
			case <-pullAllowed:
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"status":"local fixture"}`))}, nil
		}
		if scenario == "rollback" && strings.HasSuffix(path, "/containers/"+container+"/start") && failed.CompareAndSwap(false, true) {
			return &http.Response{StatusCode: 500, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("controlled candidate startup failure"))}, nil
		}
		cloned := request.Clone(request.Context())
		digest := ""
		if at := strings.Index(path, "/images/"); at >= 0 && strings.HasSuffix(path, "/json") {
			reference := strings.TrimSuffix(path[at+len("/images/"):], "/json")
			for index, pin := range pins[:len(images)] {
				if reference == pin || reference == ids[index] || index > 0 && reference == fmt.Sprintf("%s:v1.0.0-update-test.%d", imageRepository, index+1) {
					target := *request.URL
					target.Path, target.RawPath = path[:at]+"/images/"+ids[index]+"/json", ""
					cloned.URL = &target
					digest = pin
				}
			}
		}
		if request.Method == http.MethodPost && strings.HasSuffix(path, "/containers/create") {
			body, err := io.ReadAll(request.Body)
			if err != nil {
				return nil, err
			}
			var config map[string]json.RawMessage
			if err := json.Unmarshal(body, &config); err != nil {
				return nil, err
			}
			var image string
			if err := json.Unmarshal(config["Image"], &image); err != nil {
				return nil, err
			}
			for index, pin := range pins[:len(images)] {
				if image == pin {
					config["Image"] = json.RawMessage(fmt.Sprintf("%q", images[index]))
				}
			}
			body, err = json.Marshal(config)
			if err != nil {
				return nil, err
			}
			cloned.Body, cloned.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		}
		response, err := engine.RoundTrip(cloned)
		if err != nil || digest == "" || response.StatusCode != 200 {
			return response, err
		}
		defer response.Body.Close()
		var inspected map[string]json.RawMessage
		if err := json.NewDecoder(response.Body).Decode(&inspected); err != nil {
			return nil, err
		}
		data, err := json.Marshal([]string{digest})
		if err != nil {
			return nil, err
		}
		inspected["RepoDigests"] = data
		data, err = json.Marshal(inspected)
		if err != nil {
			return nil, err
		}
		response.Body, response.ContentLength = io.NopCloser(bytes.NewReader(data)), int64(len(data))
		response.Header.Set("Content-Length", fmt.Sprint(len(data)))
		return response, nil
	})
}
