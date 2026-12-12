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
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDockerUpdateRecreatesRealContainerAndRestoresFailedCandidate(t *testing.T) {
	if os.Getenv("PIPED_UPDATE_DOCKER_TESTS") != "1" {
		t.Skip("set PIPED_UPDATE_DOCKER_TESTS=1 for isolated local Docker updates")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	engine := &dockerDeployment{client: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
	}}}}
	if err := engine.negotiate(ctx); err != nil {
		t.Fatal(err)
	}
	unique := fmt.Sprintf("piped-update-fixture-%d", os.Getpid())
	images := []string{unique + ":old", unique + ":new"}
	t.Cleanup(func() {
		for _, image := range images {
			if output, err := exec.Command("docker", "image", "rm", image).CombinedOutput(); err != nil {
				t.Errorf("remove fixture image: %v: %s", err, output)
			}
		}
	})
	for i, version := range []string{"v1.0.0-update-test.1", "v1.0.0-update-test.2"} {
		binary := buildReleaseFixture(t, version)
		directory := filepath.Dir(binary)
		metadata, err := binaryMetadata(ctx, binary)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(metadata)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "piped-version.json"), encoded, 0600); err != nil {
			t.Fatal(err)
		}
		dockerfile := "FROM piped:local\nCOPY piped /usr/local/bin/piped\nCOPY piped-version.json /.piped-version.json\nENV PIPED_CONTAINER=1\nHEALTHCHECK --interval=1s --timeout=3s --retries=3 CMD [\"/usr/local/bin/piped\", \"healthcheck\"]\n"
		if err := os.WriteFile(filepath.Join(directory, "Dockerfile"), []byte(dockerfile), 0600); err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(ctx, "docker", "build", "--pull=false", "--tag", images[i], directory)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("build isolated fixture image: %v: %s", err, output)
		}
	}
	for _, scenario := range []string{"success", "rollback"} {
		t.Run(scenario, func(t *testing.T) {
			name := unique + "-" + scenario
			var oldID string
			t.Cleanup(func() {
				cleanup, stop := context.WithTimeout(context.Background(), 20*time.Second)
				defer stop()
				for _, container := range []string{name, name + "-previous-" + shortID(oldID)} {
					if _, err := engine.request(cleanup, "DELETE", "/containers/"+container+"?force=true&v=true", nil); err != nil {
						var status engineError
						if !errors.As(err, &status) || status != 404 {
							t.Error("clean up fixture container", err)
						}
					}
				}
			})
			data, err := engine.request(ctx, "POST", "/networks/create", map[string]any{"Name": name, "Driver": "bridge"})
			if err != nil {
				t.Fatal(err)
			}
			var network struct {
				ID string `json:"Id"`
			}
			if err := json.Unmarshal(data, &network); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				cleanup, stop := context.WithTimeout(context.Background(), 20*time.Second)
				defer stop()
				_, _ = engine.request(cleanup, "DELETE", "/containers/"+name+"?force=true&v=true", nil)
				if oldID != "" {
					_, _ = engine.request(cleanup, "DELETE", "/containers/"+oldID+"?force=true&v=true", nil)
				}
				if _, err := engine.request(cleanup, "DELETE", "/networks/"+network.ID, nil); err != nil {
					t.Error("clean up fixture network", err)
				}
			})
			data, err = engine.request(ctx, "GET", "/networks/"+network.ID, nil)
			if err != nil {
				t.Fatal(err)
			}
			var networkConfig struct {
				IPAM struct {
					Config []struct {
						Subnet string `json:"Subnet"`
					} `json:"Config"`
				} `json:"IPAM"`
			}
			if err := json.Unmarshal(data, &networkConfig); err != nil || len(networkConfig.IPAM.Config) == 0 {
				t.Fatal("fixture network did not receive a subnet", err)
			}
			prefix, err := netip.ParsePrefix(networkConfig.IPAM.Config[0].Subnet)
			if err != nil {
				t.Fatal(err)
			}
			// Static addresses require an explicitly configured subnet on supported
			// Docker versions. Reuse the engine's allocation without hardcoding a
			// subnet that could overlap the developer's existing networks.
			if _, err := engine.request(ctx, "DELETE", "/networks/"+network.ID, nil); err != nil {
				t.Fatal(err)
			}
			data, err = engine.request(ctx, "POST", "/networks/create", map[string]any{
				"Name": name, "Driver": "bridge",
				"IPAM": map[string]any{"Config": []map[string]string{{"Subnet": prefix.String()}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &network); err != nil {
				t.Fatal(err)
			}
			address := prefix.Addr()
			for range 10 {
				address = address.Next()
			}
			directory, _, token := initializedDataFixture(t, "0.0.0.0:8080", "https://piped.fixture")
			envFile := filepath.Join(directory, ".env")
			original, err := os.ReadFile(envFile)
			if err != nil {
				t.Fatal(err)
			}
			original = bytes.ReplaceAll(original, []byte("PIPED_DATA_DIRECTORY="+directory), []byte("PIPED_DATA_DIRECTORY=/var/lib/piped"))
			if err := os.WriteFile(envFile, original, 0600); err != nil {
				t.Fatal(err)
			}
			original, oldPlugins, newPlugins := installOfficialFixture(t, directory, "/var/lib/piped", original)
			config := map[string]any{"Image": images[0], "User": fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "Env": []string{"PIPED_CONTAINER=1"}, "ExposedPorts": map[string]any{"8080/tcp": map[string]any{}}, "HostConfig": map[string]any{"Binds": []string{directory + ":/var/lib/piped"}, "NetworkMode": name, "PortBindings": map[string]any{"8080/tcp": []map[string]string{{"HostIp": "127.0.0.1", "HostPort": loopbackFixturePort(t)}}}, "CapDrop": []string{"ALL"}, "SecurityOpt": []string{"no-new-privileges=true"}, "RestartPolicy": map[string]string{"Name": "unless-stopped"}}, "NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{name: map[string]any{"IPAMConfig": map[string]string{"IPv4Address": address.String()}, "Aliases": []string{"piped-fixture"}}}}}
			data, err = engine.request(ctx, "POST", "/containers/create?name="+name, config)
			if err != nil {
				t.Fatal(err)
			}
			var created struct {
				ID string `json:"Id"`
			}
			if err := json.Unmarshal(data, &created); err != nil {
				t.Fatal(err)
			}
			oldID = created.ID
			d := &dockerDeployment{name: name, pending: filepath.Join(privateDirectory(t), "pending.json"), client: engine.client, apiVersion: engine.apiVersion}
			if err := d.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if err := waitReady(ctx, func() bool {
				info, err := d.inspect(ctx, name)
				return err == nil && info.State.Health.Status == "healthy"
			}); err != nil {
				t.Fatal("original fixture did not become ready", err)
			}
			before, err := d.inspect(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			base := engine.client.Transport
			d.client = &http.Client{Timeout: 30 * time.Second, Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/images/create") {
					if r.URL.Query().Get("fromImage") != composeNewDigest {
						t.Error("unexpected release pull")
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"status":"local fixture already verified"}`)), Header: make(http.Header)}, nil
				}
				if strings.Contains(r.URL.Path, "/images/ghcr.io/dj0rdj3/piped@sha256:") {
					cloned := r.Clone(r.Context())
					target := *r.URL
					target.Path = d.apiVersion + "/images/" + images[1] + "/json"
					target.RawPath = ""
					cloned.URL = &target
					response, err := base.RoundTrip(cloned)
					if err != nil {
						return nil, err
					}
					body := fixtureValue(io.ReadAll(io.LimitReader(response.Body, 1<<20)))
					response.Body.Close()
					var inspected map[string]json.RawMessage
					if err := json.Unmarshal(body, &inspected); err != nil {
						return nil, err
					}
					inspected["RepoDigests"] = fixtureValue(json.Marshal([]string{composeNewDigest}))
					response.Body = io.NopCloser(bytes.NewReader(fixtureValue(json.Marshal(inspected))))
					return response, nil
				}
				if scenario == "rollback" && strings.HasSuffix(r.URL.Path, "/containers/"+name+"/start") {
					return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("injected startup failure")), Header: make(http.Header)}, nil
				}
				return base.RoundTrip(r)
			})}
			metadata, err := d.Current(ctx)
			if err != nil {
				t.Fatal(err)
			}
			pluginClient := officialHTTP(t, oldPlugins, newPlugins)
			if err := prepareOfficialPlugins(fixtureProofContext(ctx, pluginClient, metadata.Version, "v1.0.0-update-test.2"), pluginClient, directory, metadata.Version, "v1.0.0-update-test.2"); err != nil {
				t.Fatal(err)
			}
			proofContext := preparedFixtureContext(t, ctx, d, "v1.0.0-update-test.2")
			proof, err := releaseProof(proofContext, "v1.0.0-update-test.2")
			if err != nil {
				t.Fatal(err)
			}
			// Both images use this checkout's unchanged schema. Bind the synthetic
			// release proof to that schema, rather than a unit-test placeholder.
			proof.Schema = metadata.Schema
			if err := d.Prepare(proofContext, Release{Version: "v1.0.0-update-test.2"}, metadata); err != nil {
				t.Fatal(err)
			}
			if err := d.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			if err := d.Backup(ctx); err != nil {
				t.Fatal("real container did not create a verified offline checkpoint", err)
			}
			if err := d.Replace(ctx); err != nil {
				t.Fatal(err)
			}
			if scenario == "rollback" {
				if err := d.Start(ctx); err == nil {
					t.Fatal("controlled startup failure not reached")
				}
				d.client = engine.client
				if err := d.Rollback(ctx); err != nil {
					t.Fatal("real container rollback failed", err)
				}
			} else {
				if err := d.Start(ctx); err != nil {
					t.Fatal(err)
				}
				if err := d.Healthy(ctx, "v1.0.0-update-test.2"); err != nil {
					t.Fatal(err)
				}
			}
			port, err := exec.CommandContext(ctx, "docker", "port", name, "8080/tcp").Output()
			if err != nil {
				t.Fatal("container fixture port unavailable", err)
			}
			pluginVersion := "2.0.0"
			if scenario == "rollback" {
				pluginVersion = "1.0.0"
			}
			assertFixturePlugin(t, ctx, "http://"+strings.TrimSpace(string(port)), "0.0.0.0:8080", "__Host-piped_session", token, pluginVersion)
			after, err := d.inspect(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			if string(after.HostConfig["Binds"]) != string(before.HostConfig["Binds"]) || string(after.HostConfig["PortBindings"]) != string(before.HostConfig["PortBindings"]) || string(after.HostConfig["SecurityOpt"]) != string(before.HostConfig["SecurityOpt"]) {
				t.Fatal("container settings changed during replacement")
			}
			if string(after.NetworkSettings.Networks[name]["IPAddress"]) != `"`+address.String()+`"` {
				t.Fatal("static network address changed", after.NetworkSettings.Networks)
			}
			retained, err := os.ReadFile(envFile)
			if err != nil || !bytes.Equal(retained, original) {
				t.Fatal("container replacement changed configuration or encryption key", err)
			}
			installed, err := d.Current(ctx)
			if err != nil {
				t.Fatal(err)
			}
			expected := "v1.0.0-update-test.2"
			if scenario == "rollback" {
				expected = "v1.0.0-update-test.1"
			}
			if installed.Version != expected {
				t.Fatal("wrong container version after update", installed)
			}
		})
	}
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
