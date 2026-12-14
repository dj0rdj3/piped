package update

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// This fixture serves only public synthetic release data inside an isolated
// Docker network. Production URLs and certificate verification stay unchanged.
func TestCompanionHTTPSFixtureServer(t *testing.T) {
	if os.Getenv("PIPED_TEST_COMPANION_HTTPS") != "1" {
		return
	}
	server := &http.Server{Addr: ":443", ReadHeaderTimeout: 3 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/dj0rdj3/piped/releases" {
			data, err := os.ReadFile("/fixture/releases.json")
			if err != nil {
				http.Error(w, "fixture release list unavailable", 500)
				return
			}
			_, _ = w.Write(data)
			return
		}
		name := ""
		for _, version := range []string{"v1.0.0-update-test.1", "v1.0.0-update-test.2", "v1.0.0-update-test.3"} {
			if strings.HasPrefix(r.URL.Path, "/dj0rdj3/piped/releases/download/"+version+"/") {
				name = version + ".tar.gz"
			}
		}
		if name == "" {
			http.NotFound(w, r)
			return
		}
		data, err := os.ReadFile("/fixture/" + name)
		if err != nil {
			http.Error(w, "fixture unavailable", 500)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/SHA256SUMS"):
			_, _ = fmt.Fprintf(w, "%x  piped-plugins.tar.gz\n", sha256.Sum256(data))
		case strings.HasSuffix(r.URL.Path, "/piped-plugins.tar.gz"):
			_, _ = w.Write(data)
		case strings.HasSuffix(r.URL.Path, "/release-manifest.json"), strings.HasSuffix(r.URL.Path, "/release-manifest.sigstore.json"):
			version := strings.TrimSuffix(name, ".tar.gz")
			selected := "release-manifest.json"
			if strings.HasSuffix(r.URL.Path, ".sigstore.json") {
				selected = "release-manifest.sigstore.json"
			}
			proof, err := os.ReadFile("/fixture/" + version + "-" + selected)
			if err != nil {
				http.Error(w, "fixture proof unavailable", 500)
				return
			}
			_, _ = w.Write(proof)
		default:
			http.NotFound(w, r)
		}
	})}
	if err := server.ListenAndServeTLS("/fixture/cert.pem", "/fixture/key.pem"); err != nil {
		t.Fatal(err)
	}
}

func TestCompanionUpdatesEntireDeploymentFromTheRealUIEndpoint(t *testing.T) {
	if os.Getenv("PIPED_UPDATE_COMPANION_TESTS") != "1" {
		t.Skip("set PIPED_UPDATE_COMPANION_TESTS=1 for real UI companion handoffs")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	engine := &dockerDeployment{client: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
	}}}}
	if err := engine.negotiate(ctx); err != nil {
		t.Fatal(err)
	}
	tlsDir := privateDirectory(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(71), Subject: pkix.Name{CommonName: "Piped isolated release fixture"}, DNSNames: []string{"api.github.com", "github.com"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) {
		t.Helper()
		temporary := filepath.Join(tlsDir, ".next-"+name)
		if err := os.WriteFile(temporary, data, 0600); err != nil {
			t.Fatal(err)
		}
		if os.Getuid() == 0 {
			if err := os.Chown(temporary, 65532, 65532); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Rename(temporary, filepath.Join(tlsDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	write("cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}))
	write("key.pem", pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	write("registry.test", binary)
	if err := os.Chmod(filepath.Join(tlsDir, "registry.test"), 0755); err != nil {
		t.Fatal(err)
	}
	write("Dockerfile", []byte("FROM piped:local\nCOPY registry.test /registry.test\nENTRYPOINT [\"/registry.test\"]\n"))
	registryImage := fmt.Sprintf("piped-companion-registry-%d:fixture", os.Getpid())
	command := exec.CommandContext(ctx, "docker", "build", "--network=none", "--pull=false", "--tag", registryImage, tlsDir)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build TLS fixture: %v: %s", err, output)
	}
	t.Cleanup(func() {
		if output, err := exec.Command("docker", "image", "rm", registryImage).CombinedOutput(); err != nil {
			t.Errorf("remove registry fixture: %v: %s", err, output)
		}
	})
	versions := []string{"v1.0.0-update-test.1", "v1.0.0-update-test.2", "v1.0.0-update-test.3"}
	trustOverride, signers := fixtureTrustOverride(t, versions)
	images := []string{fmt.Sprintf("piped-companion-ui-%d:old", os.Getpid()), fmt.Sprintf("piped-companion-ui-%d:new", os.Getpid()), fmt.Sprintf("piped-companion-ui-%d:third", os.Getpid())}
	ids := make([]string, len(images))
	binaryPaths := make([]string, len(images))
	schemas := make([]string, len(images))
	for index, version := range versions {
		// Only release-check waiting is accelerated in these disposable images.
		// Production code, URLs, TLS, update validation and handoffs stay intact.
		overrides := []releaseBuildOverride{trustOverride, {path: "internal/update/release.go", before: "time.Since(c.checked) < time.Hour", after: "time.Since(c.checked) < time.Second"}}
		overrides = append(overrides, schemaReleaseOverrides(t, index)...)
		binary := buildReleaseFixture(t, version, overrides...)
		directory := filepath.Dir(binary)
		metadata, err := binaryMetadata(ctx, binary)
		if err != nil {
			t.Fatal(err)
		}
		binaryPaths[index] = binary
		schemas[index] = metadata.Schema
		encoded, err := json.Marshal(metadata)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "piped-version.json"), encoded, 0600); err != nil {
			t.Fatal(err)
		}
		cert, err := os.ReadFile(filepath.Join(tlsDir, "cert.pem"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "fixture-ca.pem"), cert, 0600); err != nil {
			t.Fatal(err)
		}
		dockerfile := "FROM piped:local\nCOPY piped /usr/local/bin/piped\nCOPY piped-version.json /.piped-version.json\nCOPY --chmod=0644 fixture-ca.pem /etc/ssl/certs/ca-certificates.crt\nENV PIPED_CONTAINER=1\nHEALTHCHECK --interval=1s --timeout=3s --retries=5 CMD [\"/usr/local/bin/piped\", \"healthcheck\"]\n"
		if err := os.WriteFile(filepath.Join(directory, "Dockerfile"), []byte(dockerfile), 0600); err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(ctx, "docker", "build", "--network=none", "--pull=false", "--tag", images[index], directory)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("build release fixture: %v: %s", err, output)
		}
		image := images[index]
		t.Cleanup(func() {
			if output, err := exec.Command("docker", "image", "rm", image).CombinedOutput(); err != nil {
				t.Errorf("remove release image: %v: %s", err, output)
			}
		})
		data, err := engine.request(ctx, "GET", "/images/"+image+"/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		var info struct{ ID string }
		if err := json.Unmarshal(data, &info); err != nil {
			t.Fatal(err)
		}
		ids[index] = info.ID
	}
	browserMode := os.Getenv("PIPED_UPDATE_COMPANION_BROWSER") == "1"
	for _, scenario := range []string{"success", "companion-start-failure"} {
		t.Run(scenario, func(t *testing.T) {

			if browserMode && scenario != "success" {
				t.Skip("interactive run exercises two successful browser updates")
			}
			portReservation, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			portNumber := portReservation.Addr().(*net.TCPAddr).Port
			if err := portReservation.Close(); err != nil {
				t.Fatal(err)
			}
			listen, origin, requestHost, cookieName := "0.0.0.0:8080", "https://piped.fixture", "0.0.0.0:8080", "__Host-piped_session"
			if browserMode {
				listen = fmt.Sprintf("127.0.0.1:%d", portNumber)
				origin = "http://" + listen
				requestHost = listen
				cookieName = "piped_session"
			}
			project := composeDirectoryFixture(t)
			state := filepath.Join(project, ".piped-updater-state")
			if err := os.Mkdir(state, 0700); err != nil {
				t.Fatal(err)
			}
			dataDir, original, token := initializedDataFixture(t, listen, origin)
			initialMigration := fixtureMigrationVersion(t, dataDir)
			original = bytes.ReplaceAll(original, []byte("PIPED_DATA_DIRECTORY="+dataDir), []byte("PIPED_DATA_DIRECTORY=/var/lib/piped"))
			original, oldBundle, newBundle := installOfficialFixture(t, dataDir, "/var/lib/piped", original)
			write(versions[0]+".tar.gz", oldBundle)
			write(versions[1]+".tar.gz", newBundle)
			write(versions[2]+".tar.gz", officialBundle(t, map[string][]byte{"fixture": officialArchive(t, "fixture", "3.0.0")}))
			for index, version := range versions {
				bundle, err := os.ReadFile(filepath.Join(tlsDir, version+".tar.gz"))
				if err != nil {
					t.Fatal(err)
				}
				binary, err := os.ReadFile(binaryPaths[index])
				if err != nil {
					t.Fatal(err)
				}
				pin := []string{composeOldDigest, composeNewDigest, imageRepository + "@sha256:" + strings.Repeat("3", 64)}[index]
				manifest, proof := fixtureReleaseManifest(t, signers[version], version, schemas[index], pin, map[string][]byte{"piped-plugins.tar.gz": bundle, "piped-" + runtime.GOARCH: binary})
				write(version+"-release-manifest.json", manifest)
				write(version+"-release-manifest.sigstore.json", proof)
			}
			publish := func(version string) {
				write("releases.json", []byte(fmt.Sprintf(`[{"tag_name":%q,"prerelease":true}]`, version)))
			}
			publish(versions[1])
			name := fmt.Sprintf("piped-companion-ui-%d-%s", os.Getpid(), scenario)
			helperName := name + "-updater"
			networkName := name + "-network"
			encoded, err := engine.request(ctx, "POST", "/networks/create", map[string]any{"Name": networkName, "Driver": "bridge", "Internal": true})
			if err != nil {
				t.Fatal(err)
			}
			var network struct{ ID string }
			if err := json.Unmarshal(encoded, &network); err != nil {
				t.Fatal(err)
			}
			registryName := name + "-registry"
			var fixtureVolumes []string
			// Cleanup uses exact fixture identities, never general pruning.
			t.Cleanup(func() {
				cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
				defer stop()
				listed, err := engine.request(cleanup, "GET", "/containers/json?all=true", nil)
				if err != nil {
					t.Error(err)
					return
				}
				var containers []struct {
					ID     string
					Names  []string
					Labels map[string]string
				}
				if err := json.Unmarshal(listed, &containers); err != nil {
					t.Error(err)
					return
				}
				var journal dockerJournal
				_ = readUpdateState(state, "update.json", &journal)
				var result handoffResult
				_ = readUpdateState(state, "result.json", &result)
				for _, container := range containers {
					owned := container.Labels["com.docker.compose.project"] == name || container.ID == journal.CompanionWorker() || container.ID == result.Worker || journal.Nonce != "" && container.Labels["io.piped.update.maintenance"] == journal.Nonce
					for _, n := range container.Names {
						owned = owned || n == "/"+registryName
					}
					if owned {
						if _, err := engine.request(cleanup, "DELETE", "/containers/"+container.ID+"?force=true&v=true", nil); err != nil {
							t.Error(err)
						}
					}
				}
				for _, volume := range fixtureVolumes {
					if _, err := engine.request(cleanup, "DELETE", "/volumes/"+volume, nil); err != nil {
						var status engineError
						if !errors.As(err, &status) || status != 404 {
							t.Error("remove isolated anonymous fixture volume", err)
						}
					}
				}
				if _, err := engine.request(cleanup, "DELETE", "/networks/"+name+"_ingress", nil); err != nil {
					var status engineError
					if !errors.As(err, &status) || status != 404 {
						t.Error(err)
					}
				}
				if _, err := engine.request(cleanup, "DELETE", "/networks/"+network.ID, nil); err != nil {
					t.Error(err)
				}
			})
			uid, gid := os.Getuid(), os.Getgid()
			if uid == 0 {
				uid, gid = 65532, 65532
			}
			if os.Getuid() == 0 {
				if err := filepath.WalkDir(tlsDir, func(path string, _ os.DirEntry, err error) error {
					if err != nil {
						return err
					}
					return os.Chown(path, uid, gid)
				}); err != nil {
					t.Fatal(err)
				}
			}
			config := map[string]any{"Image": registryImage, "User": fmt.Sprintf("%d:%d", uid, gid), "Cmd": []string{"-test.run=^TestCompanionHTTPSFixtureServer$"}, "Env": []string{"PIPED_TEST_COMPANION_HTTPS=1"}, "HostConfig": map[string]any{"Binds": []string{tlsDir + ":/fixture:ro"}, "NetworkMode": networkName, "CapDrop": []string{"ALL"}, "SecurityOpt": []string{"no-new-privileges=true"}, "Sysctls": map[string]string{"net.ipv4.ip_unprivileged_port_start": "0"}}, "NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{networkName: map[string]any{}}}}
			encoded, err = engine.request(ctx, "POST", "/containers/create?name="+registryName, config)
			if err != nil {
				t.Fatal(err)
			}
			var registry struct{ ID string }
			if err := json.Unmarshal(encoded, &registry); err != nil {
				t.Fatal(err)
			}
			if _, err := engine.request(ctx, "POST", "/containers/"+registry.ID+"/start", nil); err != nil {
				t.Fatal(err)
			}
			inspected, err := engine.inspect(ctx, registry.ID)
			if err != nil {
				t.Fatal(err)
			}
			var registryIP string
			if err := json.Unmarshal(inspected.NetworkSettings.Networks[networkName]["IPAddress"], &registryIP); err != nil {
				t.Fatal(err)
			}
			proxyPath := filepath.Join(privateDirectory(t), "engine.sock")
			listener, err := net.Listen("unix", proxyPath)
			if err != nil {
				t.Fatal(err)
			}
			pullAllowed := make(chan struct{})
			var unused atomic.Bool
			registryTransport := composeRegistryFixture(t, engine.client.Transport, images, ids, name, "success", &unused, pullAllowed)
			var failed atomic.Bool
			var holdWorkerCleanup atomic.Bool
			holdWorkerCleanup.Store(scenario == "success" && !browserMode)
			proxy := &http.Server{ReadHeaderTimeout: 3 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				request := r.Clone(r.Context())
				request.RequestURI = ""
				request.URL.Scheme, request.URL.Host = "http", "docker"
				if holdWorkerCleanup.Load() && request.Method == "DELETE" && strings.Contains(request.URL.Path, "/containers/") {
					target := strings.TrimPrefix(request.URL.Path, engine.apiVersion+"/containers/")
					info, err := engine.inspect(request.Context(), target)
					if err == nil && strings.HasPrefix(strings.TrimPrefix(info.Name, "/"), "piped-update-handoff-") {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
				}
				if scenario == "companion-start-failure" && request.Method == "POST" && strings.HasSuffix(request.URL.Path, "/start") {
					target := strings.TrimSuffix(strings.TrimPrefix(request.URL.Path, engine.apiVersion+"/containers/"), "/start")
					info, err := engine.inspect(request.Context(), target)
					if err == nil && strings.TrimPrefix(info.Name, "/") == helperName && info.Image == ids[1] && failed.CompareAndSwap(false, true) {
						w.WriteHeader(503)
						return
					}
				}
				response, err := registryTransport.RoundTrip(request)
				if err != nil {
					http.Error(w, "fixture engine failed", 502)
					return
				}
				defer response.Body.Close()
				for k, v := range response.Header {
					w.Header()[k] = v
				}
				w.WriteHeader(response.StatusCode)
				_, _ = io.Copy(w, response.Body)
			})}
			go func() { _ = proxy.Serve(listener) }()
			defer proxy.Close()
			manifest := map[string]any{"services": map[string]any{
				"piped":         map[string]any{"image": images[0], "container_name": name, "user": fmt.Sprintf("%d:%d", uid, gid), "labels": map[string]string{"io.piped.compose.updates": "true"}, "volumes": []string{dataDir + ":/var/lib/piped"}, "ports": []string{fmt.Sprintf("127.0.0.1:%d:8080", portNumber)}, "networks": []string{"default", "ingress"}, "extra_hosts": []string{"api.github.com:" + registryIP, "github.com:" + registryIP}, "cap_drop": []string{"ALL"}, "security_opt": []string{"no-new-privileges:true"}, "restart": "unless-stopped"},
				"piped-updater": map[string]any{"image": images[0], "container_name": helperName, "user": fmt.Sprintf("%d:%d", uid, gid), "command": []string{"updater", "--container", name, "--updater-container", helperName, "--directory", dataDir, "--compose-directory", project, "--state-directory", state}, "volumes": []string{dataDir + ":" + dataDir, dataDir + ":/var/lib/piped", project + ":" + project, proxyPath + ":/var/run/docker.sock"}, "extra_hosts": []string{"api.github.com:" + registryIP, "github.com:" + registryIP}, "cap_drop": []string{"ALL"}, "security_opt": []string{"no-new-privileges:true"}, "restart": "unless-stopped", "healthcheck": map[string]bool{"disable": true}},
			}, "networks": map[string]any{"default": map[string]any{"external": true, "name": networkName}, "ingress": map[string]any{}}}

			for serviceName, value := range manifest["services"].(map[string]any) {
				service := value.(map[string]any)
				service["volumes"] = append(service["volumes"].([]string), "/fixture-anonymous")
				service["mem_limit"], service["memswap_limit"] = "1g", "1g"
				service["cpus"], service["pids_limit"] = 2, 256
				if serviceName == "piped-updater" {
					service["cpus"], service["pids_limit"] = 1, 128
				}
				service["environment"] = map[string]string{"GOMEMLIMIT": "768MiB"}
			}

			if browserMode {
				service := manifest["services"].(map[string]any)["piped"].(map[string]any)
				delete(service, "ports")
				delete(service, "networks")
				service["network_mode"] = "host"
			}
			base, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(project, "compose.yaml"), base, 0600); err != nil {
				t.Fatal(err)
			}
			if os.Getuid() == 0 {
				for _, dir := range []string{project, dataDir, tlsDir, filepath.Dir(proxyPath)} {
					if err := filepath.WalkDir(dir, func(path string, _ os.DirEntry, err error) error {
						if err != nil {
							return err
						}
						return os.Chown(path, uid, gid)
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
			updatesStarted := false
			composeCalls := 0
			compose := func(args ...string) []byte {
				t.Helper()
				if updatesStarted {
					t.Fatal("Compose was invoked after UI updates began")
				}
				composeCalls++
				command := exec.CommandContext(ctx, "docker", append([]string{"--host", "unix://" + proxyPath, "compose", "--env-file", "/dev/null", "--project-name", name}, args...)...)
				command.Dir = project
				for _, entry := range os.Environ() {
					k, _, _ := strings.Cut(entry, "=")
					if !strings.HasPrefix(k, "COMPOSE_") && !strings.HasPrefix(k, "DOCKER_") {
						command.Env = append(command.Env, entry)
					}
				}
				output, err := command.CombinedOutput()
				if err != nil {
					t.Fatalf("Compose fixture startup: %v: %s", err, output)
				}
				return output
			}
			compose("up", "-d")
			app := &dockerDeployment{name: name, client: engine.client, apiVersion: engine.apiVersion}
			if err := app.waitHealthy(ctx, 30*time.Second); err != nil {
				logs, _ := exec.Command("docker", "logs", name).CombinedOutput()
				t.Fatalf("fixture app health: %v: %s", err, logs)
			}
			appInfo, err := engine.inspect(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			port := requestHost
			if !browserMode {
				port = strings.TrimSpace(string(compose("port", "piped", "8080")))
			}
			initialComposeCalls := composeCalls
			updatesStarted = true
			request := func(method, version string) (Status, int) {
				t.Helper()
				var progress Status
				if readUpdateState(dataDir, progressName, &progress) == nil && progress.Phase == "failed" {
					logs, _ := exec.Command("docker", "logs", "--tail", "20", helperName).CombinedOutput()
					t.Fatalf("isolated updater entered a terminal failure: %s: %s", progress.Message, logs)
				}
				body := ""
				if method == "POST" {
					body = fmt.Sprintf(`{"version":%q}`, version)
				}
				req, err := http.NewRequestWithContext(ctx, method, "http://"+port+"/api/update", strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Host = requestHost
				req.Header.Set("Origin", origin)
				req.Header.Set("X-Piped-Request", "1")
				req.Header.Set("Content-Type", "application/json")
				req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
				response, err := healthClient().Do(req)
				if err != nil {
					if method == "GET" {
						return Status{}, 0
					}
					t.Fatal(err)
				}
				defer response.Body.Close()
				var status Status
				if method == "GET" && response.StatusCode == 200 {
					if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
						t.Fatal(err)
					}
				}
				return status, response.StatusCode
			}

			previous := map[string]string{name: appInfo.ID}
			helperInfo, err := engine.inspect(ctx, helperName)
			if err != nil {
				t.Fatal(err)
			}
			previous[helperName] = helperInfo.ID
			volumes := map[string]string{}
			for _, info := range []containerInfo{appInfo, helperInfo} {
				for _, mount := range info.Mounts {
					if mount.Destination == "/fixture-anonymous" && mount.Type == "volume" && mount.Name != "" {
						volumes[strings.TrimPrefix(info.Name, "/")] = mount.Name
						fixtureVolumes = append(fixtureVolumes, mount.Name)
					}
				}
			}
			if len(volumes) != 2 {
				t.Fatal("fixture did not allocate independent anonymous volumes", volumes)
			}
			rounds := 2
			if scenario != "success" {
				rounds = 1
			}
			if browserMode {
				close(pullAllowed)
				t.Logf("BROWSER FIXTURE READY: %s (test account update-fixture)", origin)
			}
			previousNonce := ""
			for round := 1; round <= rounds; round++ {
				target := versions[round]
				if err := waitReady(ctx, func() bool {
					status, code := request("GET", "")
					return code == 200 && status.Managed && status.Available.Version == target
				}); err != nil {
					t.Fatal("next release did not become available", target, err)
				}
				if !browserMode {
					if _, code := request("POST", target); code != 202 {
						t.Fatal("UI update rejected", target, code)
					}
					if round == 1 {
						close(pullAllowed)
					}
				} else {
					t.Logf("BROWSER UPDATE READY: %s", target)
				}
				expectedPhase, expectedIndex, pluginVersion := "complete", round, fmt.Sprintf("%d.0.0", round+1)
				if scenario != "success" {
					expectedPhase, expectedIndex, pluginVersion = "rolled_back", 0, "1.0.0"
				}
				if holdWorkerCleanup.Load() && round == 1 {
					if err := waitReady(ctx, func() bool {
						var result handoffResult
						_, pendingErr := os.Lstat(filepath.Join(state, "update.json"))
						return errors.Is(pendingErr, os.ErrNotExist) && readUpdateState(state, "result.json", &result) == nil && result.Status.Current == target
					}); err != nil {
						t.Fatal("update did not reach durable worker cleanup", err)
					}
					publish(versions[2])
					if _, err := engine.request(ctx, "POST", "/containers/"+helperName+"/restart?t=15", nil); err != nil {
						t.Fatal("could not restart only the companion during worker cleanup", err)
					}
					checking, stopChecking := context.WithTimeout(ctx, 20*time.Second)
					err := waitReady(checking, func() bool {
						status, code := request("GET", "")
						return code == http.StatusOK && status.Phase == "checking" && status.Current == target
					})
					stopChecking()
					if err != nil {
						t.Fatal("restarted companion lost its completed-worker fence", err)
					}
					if _, code := request("POST", versions[2]); code != http.StatusConflict {
						t.Fatal("companion restart admitted an update before previous worker cleanup", code)
					}
					holdWorkerCleanup.Store(false)
					t.Log("VERIFIED companion restart with completed worker retained: next UI update blocked until cleanup")
				}
				if err := waitReady(ctx, func() bool {
					status, code := request("GET", "")
					return code == 200 && status.Phase == expectedPhase && status.Current == versions[expectedIndex]
				}); err != nil {
					logs, _ := exec.Command("docker", "logs", helperName).CombinedOutput()
					t.Fatalf("UI did not report completed handoff to %s: %v: %s", target, err, logs)
				}
				liveIDs := map[string]string{}
				for _, container := range []string{name, helperName} {
					info, err := engine.inspect(ctx, container)
					if err != nil || info.Image != ids[expectedIndex] || !info.State.Running {
						t.Fatal("UI did not select both live container images", container, err)
					}
					if scenario == "success" && info.ID == previous[container] {
						t.Fatal("UI update did not replace container", container)
					}
					if scenario != "success" && info.ID != previous[container] {
						t.Fatal("rollback did not restore the previous container", container)
					}
					volumePreserved := false
					for _, mount := range info.Mounts {
						if mount.Destination == "/fixture-anonymous" {
							volumePreserved = mount.Type == "volume" && mount.Name == volumes[container]
						}
					}
					if !volumePreserved {
						t.Fatal("update lost the original allocated anonymous volume", container, round)
					}
					var limits struct{ Memory, MemorySwap, NanoCpus, PidsLimit int64 }
					if err := json.Unmarshal(fixtureValue(json.Marshal(info.HostConfig)), &limits); err != nil {
						t.Fatal(err)
					}
					cpu, pids := int64(2_000_000_000), int64(256)
					if container == helperName {
						cpu, pids = 1_000_000_000, 128
					}
					if limits.Memory != 1<<30 || limits.MemorySwap != 1<<30 || limits.NanoCpus != cpu || limits.PidsLimit != pids {
						t.Fatal("replacement lost resource limits", container, limits)
					}
					var environment []string
					if err := json.Unmarshal(info.Config["Env"], &environment); err != nil {
						t.Fatal(err)
					}
					if !slices.Contains(environment, "GOMEMLIMIT=768MiB") {
						t.Fatal("replacement lost Go memory budget", container)
					}
					for _, image := range images {
						if _, err := engine.request(ctx, "GET", "/images/"+image+"/json", nil); err != nil {
							t.Fatal("updater deleted a pre-existing fixture image", image, err)
						}
					}

					liveIDs[container] = info.ID
					var user string
					if err := json.Unmarshal(info.Config["User"], &user); err != nil || user != fmt.Sprintf("%d:%d", uid, gid) {
						t.Fatal("container identity changed", container, err)
					}
					if container == name {
						for _, mount := range info.Mounts {
							if strings.Contains(mount.Source, "engine.sock") || mount.Source == project {
								t.Fatal("app acquired privileged mounts")
							}
						}
					}
				}
				assertFixturePlugin(t, ctx, "http://"+port, requestHost, cookieName, token, pluginVersion)
				report, err := app.execMaintenance(ctx, liveIDs[name], "database-version")
				var database struct {
					Schema     string `json:"schema"`
					Pending    int    `json:"pending_migrations"`
					Migrations []struct {
						Version int `json:"version"`
					} `json:"migrations"`
				}
				if err != nil || json.Unmarshal(report, &database) != nil || database.Schema != schemas[expectedIndex] || database.Pending != 0 || len(database.Migrations) == 0 || database.Migrations[len(database.Migrations)-1].Version != initialMigration+expectedIndex {
					t.Fatalf("Compose update did not preserve the expected schema: %v: %s", err, report)
				}
				retained, err := os.ReadFile(filepath.Join(dataDir, ".env"))
				if err != nil || !bytes.Equal(retained, original) {
					t.Fatal("configuration or deployment key changed", err)
				}
				retained, err = os.ReadFile(filepath.Join(project, "compose.yaml"))
				if err != nil || !bytes.Equal(retained, base) {
					t.Fatal("base Compose manifest changed", err)
				}
				if _, err := os.Stat(filepath.Join(state, "update.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("handoff journal remained active", err)
				}
				var result handoffResult
				if err := readUpdateState(state, "result.json", &result); err != nil {
					t.Fatal(err)
				}
				if result.Nonce == previousNonce || result.HelperVersion != versions[expectedIndex] || result.Status.Phase != expectedPhase {
					t.Fatal("handoff reused stale completion", result)
				}
				if err := waitReady(ctx, func() bool {
					_, err := engine.inspect(ctx, result.Worker)
					var code engineError
					return errors.As(err, &code) && code == 404
				}); err != nil {
					t.Fatal("temporary worker did not remove itself", err)
				}
				var pin composeOverride
				expectedPin := []string{composeOldDigest, composeNewDigest, imageRepository + "@sha256:" + strings.Repeat("3", 64)}[expectedIndex]
				data, err := os.ReadFile(filepath.Join(project, composeOverrideName))
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(data, &pin); err != nil || pin.Services["piped"].Image != expectedPin || pin.Services["piped-updater"].Image != expectedPin {
					t.Fatal("managed pin did not select both versions", err, pin)
				}
				if composeCalls != initialComposeCalls {
					t.Fatal("Compose was touched between UI updates")
				}
				t.Logf("VERIFIED UI STEP %d: app=%s %s companion=%s %s nonce=%s worker removed; Compose calls after first update=0", round, versions[expectedIndex], liveIDs[name], result.HelperVersion, liveIDs[helperName], result.Nonce)
				previous, previousNonce = liveIDs, result.Nonce
				if round < rounds {
					if browserMode {
						marker := filepath.Join(tlsDir, "next-release")
						t.Logf("BROWSER FIRST UPDATE COMPLETE. Next-release fixture marker: %s", marker)
						if err := waitReady(ctx, func() bool { _, err := os.Stat(marker); return err == nil }); err != nil {
							t.Fatal(err)
						}
					}
					publish(versions[round+1])
				}
			}
			if browserMode {
				marker := filepath.Join(tlsDir, "browser-finished")
				t.Logf("BROWSER FINAL UPDATE COMPLETE. Cleanup marker after observing final dialog: %s", marker)
				if err := waitReady(ctx, func() bool { _, err := os.Stat(marker); return err == nil }); err != nil {
					t.Fatal(err)
				}
			}
			if scenario != "success" && !failed.Load() {
				t.Fatal("controlled companion failure was not reached")
			}

		})
	}
}

func (j dockerJournal) CompanionWorker() string {
	if j.Companion == nil {
		return ""
	}
	return j.Companion.Worker
}
