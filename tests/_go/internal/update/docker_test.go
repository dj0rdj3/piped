package update

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const oldContainerID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const newContainerID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
const candidateContainerID = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
const imageID = "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"

func archiveMetadata(t *testing.T, metadata Metadata) string {
	t.Helper()
	data, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	var buffer bytes.Buffer
	archive := tar.NewWriter(&buffer)
	if err := archive.WriteHeader(&tar.Header{Name: "piped-version.json", Mode: 0444, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.String()
}

func containerFixture(t *testing.T, id, name, nonce string, running bool) containerInfo {
	t.Helper()
	var info containerInfo
	data := `{"Id":"` + id + `","Name":"/` + name + `","Image":"sha256:` + strings.Repeat("a", 64) + `","Config":{"Image":"ghcr.io/dj0rdj3/piped:beta","Env":["PIPED_CONTAINER=1"],"Labels":{"deployment":"kept","io.piped.update":"` + nonce + `"},"WorkingDir":"/var/lib/piped","User":"10001:10001"},"HostConfig":{"AutoRemove":false,"LogConfig":{"Type":"local","Config":{"max-size":"10m","max-file":"3"}},"Binds":["/private/piped:/var/lib/piped"],"PortBindings":{"8080/tcp":[{"HostIp":"127.0.0.1","HostPort":"8080"}]},"RestartPolicy":{"Name":"unless-stopped"},"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges=true"]},"NetworkSettings":{"Networks":{"private":{"NetworkID":"engine-generated","EndpointID":"must-not-be-reused","IPAddress":"172.20.0.2","IPAMConfig":{"IPv4Address":"172.20.0.2"},"Aliases":["piped","jobs"],"DriverOpts":{"opt":"kept"}}}},"State":{"Running":true,"Health":{"Status":"healthy"}}}`
	if err := json.Unmarshal([]byte(data), &info); err != nil {
		t.Fatal(err)
	}
	info.State.Running = running
	return info
}

func dockerFixture(t *testing.T, handle func(*http.Request) (int, string)) *dockerDeployment {
	t.Helper()
	preflightContainer := ""
	preflightExecution := "c32e9a62a4d306f17d0a8fc0389165ec901e89a209cd98a018cb7d33cc2e2b8a"
	return &dockerDeployment{name: "piped", pending: filepath.Join(t.TempDir(), "pending.json"), apiVersion: "/v1.57", client: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "docker" || r.URL.Scheme != "http" {
			t.Errorf("unexpected Docker origin: %s", r.URL)
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/images/json") {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(encodeFixture(t, []map[string]string{{"Id": composeOldImage}, {"Id": imageID}}))), Header: make(http.Header), Request: r}, nil
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/exec") && r.Body != nil {
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			var command struct {
				Cmd                          []string
				Privileged, Tty, AttachStdin bool
			}
			if err := json.Unmarshal(data, &command); err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(command.Cmd, []string{"/usr/local/bin/piped", "update-checkpoint", "--action", "preflight"}) {
				if command.Privileged || command.Tty || command.AttachStdin {
					t.Fatal("preflight requested elevated or interactive execution")
				}
				preflightContainer = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1.57/containers/"), "/exec")
				return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader(`{"Id":"` + preflightExecution + `"}`)), Header: make(http.Header), Request: r}, nil
			}
		}
		if preflightContainer != "" && r.Method == http.MethodPost && r.URL.Path == "/v1.57/exec/"+preflightExecution+"/start" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
		}
		if preflightContainer != "" && r.Method == http.MethodGet && r.URL.Path == "/v1.57/exec/"+preflightExecution+"/json" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ContainerID":"` + preflightContainer + `","Running":false,"ExitCode":0}`)), Header: make(http.Header), Request: r}, nil
		}
		status, body := handle(r)
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: r}, nil
	})}}
}

func encodeFixture(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDockerUpdatePreservesDeploymentAndVerifiesBeforeStopping(t *testing.T) {
	old := containerFixture(t, oldContainerID, "piped", "", true)
	current := Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
	updated := Metadata{Version: "v1.0.1", Schema: current.Schema}
	var calls []string
	var clone map[string]json.RawMessage
	var disconnected bool
	d := dockerFixture(t, func(r *http.Request) (int, string) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if strings.Contains(r.URL.Path, "/containers/piped-update-check-") {
			if r.Method == "DELETE" {
				return 204, ""
			}
			return 200, archiveMetadata(t, updated)
		}
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/v1.57") {
		case "GET /containers/piped/archive":
			return 200, archiveMetadata(t, current)
		case "GET /containers/piped/json":
			return 200, encodeFixture(t, old)
		case "POST /images/create":
			if r.URL.Query().Get("fromImage") != composeNewDigest {
				t.Error("mutable or foreign image selected")
			}
			return 200, "{\"status\":\"Pull complete\"}\n"
		case "GET /images/" + composeNewDigest + "/json":
			return 200, `{"Id":"` + imageID + `","RepoDigests":["` + composeNewDigest + `"]}`
		case "POST /containers/create":
			if strings.HasPrefix(r.URL.Query().Get("name"), "piped-update-check-") {
				return 201, `{"Id":"` + candidateContainerID + `"}`
			}
			if !disconnected {
				t.Error("static network address was not released before replacement")
			}
			if err := json.NewDecoder(r.Body).Decode(&clone); err != nil {
				t.Error(err)
			}
			return 201, `{"Id":"` + newContainerID + `"}`
		case "GET /containers/" + candidateContainerID + "/archive":
			return 200, archiveMetadata(t, updated)
		case "DELETE /containers/" + candidateContainerID:
			return 204, ""
		case "POST /containers/" + oldContainerID + "/stop":
			return 204, ""
		case "POST /networks/private/disconnect":
			disconnected = true
			return 200, ""
		case "POST /containers/" + oldContainerID + "/rename":
			return 204, ""
		case "POST /containers/piped/start":
			old = containerFixture(t, newContainerID, "piped", "", true)
			return 204, ""
		case "DELETE /containers/" + oldContainerID:
			return 204, ""
		default:
			t.Errorf("unexpected engine operation: %s", r.URL)
			return 500, "unexpected"
		}
	})
	metadata, err := d.Current(context.Background())
	if err != nil || metadata != current {
		t.Fatal(metadata, err)
	}
	if err := d.Prepare(preparedFixtureContext(t, context.Background(), d, "v1.0.1"), Release{Version: "v1.0.1"}, current); err != nil {
		t.Fatal(err)
	}
	for _, call := range calls {
		if strings.Contains(call, "/stop") || strings.Contains(call, "/rename") {
			t.Fatal("preparation stopped the running container", calls)
		}
	}
	if err := d.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Replace(context.Background()); err != nil {
		t.Fatal(err)
	}
	var selected string
	if err := json.Unmarshal(clone["Image"], &selected); err != nil || selected != imageID {
		t.Fatal("replacement used a mutable tag", selected, err)
	}
	for _, field := range []string{"Env", "WorkingDir", "User"} {
		if !bytes.Equal(clone[field], d.old.Config[field]) {
			t.Errorf("lost container field %s", field)
		}
	}
	var hostConfig map[string]json.RawMessage
	if err := json.Unmarshal(clone["HostConfig"], &hostConfig); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hostConfig, d.old.HostConfig) {
		t.Fatal("ports, mounts, restart policy, or sandbox changed", hostConfig)
	}
	var networking struct {
		Endpoints map[string]map[string]json.RawMessage `json:"EndpointsConfig"`
	}
	if err := json.Unmarshal(clone["NetworkingConfig"], &networking); err != nil {
		t.Fatal(err)
	}
	if networking.Endpoints["private"]["EndpointID"] != nil || networking.Endpoints["private"]["IPAddress"] != nil {
		t.Fatal("reused Docker-generated network identities")
	}
	if string(networking.Endpoints["private"]["IPAMConfig"]) != `{"IPv4Address":"172.20.0.2"}` {
		t.Fatal("lost requested static address", networking)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Healthy(context.Background(), updated.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d.pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("successful update not committed", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDockerPreparationFailuresNeverStopCurrentContainer(t *testing.T) {
	for _, scenario := range []string{"invalid-version", "inspect", "invalid-inspect", "invalid-id", "auto-remove", "pull", "pull-stream", "pull-event", "image-inspect", "image-json", "image-id", "candidate-create", "candidate-cleanup", "metadata-fetch", "metadata-archive", "metadata-json", "metadata-version", "metadata-schema", "metadata-hex-schema", "incompatible-schema", "unexpected-version", "occupied-journal"} {
		t.Run(scenario, func(t *testing.T) {
			current := Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
			metadata := Metadata{Version: "v1.0.1", Schema: current.Schema}
			old := containerFixture(t, oldContainerID, "piped", "", true)
			if scenario == "auto-remove" {
				old.HostConfig["AutoRemove"] = json.RawMessage("true")
			}
			d := dockerFixture(t, func(r *http.Request) (int, string) {
				requestPath := r.URL.Path
				if strings.Contains(requestPath, "/containers/piped-update-check-") {
					if r.Method == "DELETE" {
						if scenario == "candidate-cleanup" {
							return 500, "failed cleanup"
						}
						return 204, ""
					}
					requestPath = "/v1.57/containers/" + candidateContainerID + "/archive"
				}
				switch r.Method + " " + strings.TrimPrefix(requestPath, "/v1.57") {
				case "GET /containers/piped/json":
					if scenario == "inspect" {
						return 404, "missing"
					}
					if scenario == "invalid-inspect" {
						return 200, "{"
					}
					if scenario == "invalid-id" {
						return 200, `{"Id":"../../other"}`
					}
					return 200, encodeFixture(t, old)
				case "POST /images/create":
					if scenario == "pull" {
						return 503, "unavailable"
					}
					if scenario == "pull-stream" {
						return 200, "{"
					}
					if scenario == "pull-event" {
						return 200, `{"error":"unauthorized"}`
					}
					return 200, `{"status":"ready"}`
				case "GET /images/" + composeNewDigest + "/json":
					if scenario == "image-inspect" {
						return 404, "missing"
					}
					if scenario == "image-json" {
						return 200, "{"
					}
					if scenario == "image-id" {
						return 200, `{"Id":"untrusted"}`
					}
					return 200, `{"Id":"` + imageID + `","RepoDigests":["` + composeNewDigest + `"]}`
				case "POST /containers/create":
					if scenario == "candidate-create" {
						return 500, "failure"
					}
					if scenario == "candidate-json" {
						return 200, "{"
					}
					if scenario == "candidate-id" {
						return 200, `{"Id":"other"}`
					}
					return 201, `{"Id":"` + candidateContainerID + `"}`
				case "GET /containers/" + candidateContainerID + "/archive":
					switch scenario {
					case "metadata-fetch":
						return 404, "missing"
					case "metadata-archive":
						return 200, "broken tar"
					case "metadata-json":
						var b bytes.Buffer
						w := tar.NewWriter(&b)
						if err := w.WriteHeader(&tar.Header{Name: "piped-version.json", Size: 1}); err != nil {
							t.Error(err)
						}
						if _, err := w.Write([]byte("{")); err != nil {
							t.Error(err)
						}
						if err := w.Close(); err != nil {
							t.Error(err)
						}
						return 200, b.String()
					case "metadata-version":
						metadata.Version = "evil"
					case "metadata-schema":
						metadata.Schema = "bad"
					case "metadata-hex-schema":
						metadata.Schema = strings.Repeat("z", 64)
					case "incompatible-schema":
						metadata.Schema = strings.Repeat("b", 64)
					case "unexpected-version":
						metadata.Version = "v9.0.0"
					}
					return 200, archiveMetadata(t, metadata)
				case "DELETE /containers/" + candidateContainerID:
					return 204, ""
				default:
					t.Errorf("preparation mutated deployment: %s %s", r.Method, r.URL)
					return 500, "unexpected"
				}
			})
			version := "v1.0.1"
			if scenario == "invalid-version" {
				version = "../../evil"
			}
			if scenario == "occupied-journal" {
				if err := os.WriteFile(d.pending, []byte("do not replace"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := d.Prepare(preparedFixtureContext(t, context.Background(), d, version), Release{Version: version}, current); err == nil {
				t.Fatal("unverified image accepted")
			}
		})
	}
}

func TestDockerRecoveryRestoresOnlyItsOwnReplacement(t *testing.T) {
	for _, scenario := range []string{"success", "already-original", "unrelated", "inspect-old", "remove-new", "rename-old", "connect", "start", "unhealthy"} {
		t.Run(scenario, func(t *testing.T) {
			old := containerFixture(t, oldContainerID, "piped-previous-aaaaaaaaaaaa", "", false)
			old.NetworkSettings.Networks = nil
			if scenario == "already-original" {
				old.Name = "/piped"
				old.State.Running = true
			}
			newInfo := containerFixture(t, newContainerID, "piped", strings.Repeat("1", 32), true)
			if scenario == "unrelated" {
				newInfo.Config["Labels"] = json.RawMessage(`{"deployment":"someone-else"}`)
			}
			started := false
			d := dockerFixture(t, func(r *http.Request) (int, string) {
				switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/v1.57") {
				case "GET /containers/" + oldContainerID + "/json":
					if scenario == "inspect-old" {
						return 404, "missing"
					}
					return 200, encodeFixture(t, old)
				case "GET /containers/piped/json":
					if started || scenario == "already-original" {
						old.State.Running = true
						if scenario == "unhealthy" {
							old.State.Health.Status = "unhealthy"
						}
						return 200, encodeFixture(t, old)
					}
					return 200, encodeFixture(t, newInfo)
				case "DELETE /containers/" + newContainerID:
					if scenario == "remove-new" {
						return 500, "failed"
					}
					return 204, ""
				case "POST /containers/" + oldContainerID + "/rename":
					if scenario == "rename-old" {
						return 500, "failed"
					}
					return 204, ""
				case "POST /networks/private/connect":
					if scenario == "connect" {
						return 500, "failed"
					}
					return 200, ""
				case "POST /containers/piped/start":
					if scenario == "start" {
						return 500, "failed"
					}
					started = true
					return 204, ""
				default:
					t.Errorf("unexpected recovery operation: %s %s", r.Method, r.URL)
					return 500, "unexpected"
				}
			})
			d.journal = dockerJournal{Old: oldContainerID, Nonce: strings.Repeat("1", 32), Networks: map[string]map[string]json.RawMessage{"private": {"Aliases": json.RawMessage(`["piped"]`)}}}
			if err := os.WriteFile(d.pending, []byte("pending"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if scenario == "unhealthy" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			err := d.Rollback(ctx)
			if scenario == "success" || scenario == "already-original" {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(d.pending); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("recovery not committed", err)
				}
			} else if err == nil {
				t.Fatal("unsafe recovery accepted")
			}
		})
	}
}

func TestDockerTransportErrorsAndNegotiation(t *testing.T) {
	d := dockerFixture(t, func(*http.Request) (int, string) { return 200, `{"ApiVersion":"1.57"}` })
	d.apiVersion = ""
	if err := d.negotiate(context.Background()); err != nil || d.apiVersion != "/v1.57" {
		t.Fatal(d.apiVersion, err)
	}
	for _, body := range []string{"{", `{"ApiVersion":"evil/../../"}`} {
		d = dockerFixture(t, func(*http.Request) (int, string) { return 200, body })
		if err := d.negotiate(context.Background()); err == nil {
			t.Fatal("invalid engine version accepted")
		}
	}
	d = dockerFixture(t, func(*http.Request) (int, string) { return 500, "failure" })
	if err := d.negotiate(context.Background()); err == nil {
		t.Fatal("engine failure ignored")
	}
	if _, err := d.request(context.Background(), "GET", "/x", make(chan int)); err == nil {
		t.Fatal("invalid request body accepted")
	}
	if _, err := d.request(context.Background(), "GET", "/\x00", nil); err == nil {
		t.Fatal("invalid request target accepted")
	}
	d.client.Transport = transportFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") })
	if _, err := d.request(context.Background(), "GET", "/x", nil); err == nil {
		t.Fatal("transport failure ignored")
	}
	d.client.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: failingBody{}, Header: make(http.Header)}, nil
	})
	if _, err := d.request(context.Background(), "GET", "/x", nil); err == nil {
		t.Fatal("truncated response accepted")
	}
	d = dockerFixture(t, func(*http.Request) (int, string) { return 200, strings.Repeat("x", 16<<20+1) })
	if _, err := d.request(context.Background(), "GET", "/x", nil); err == nil {
		t.Fatal("oversized engine response accepted")
	}
	for _, name := range []string{"../../other", "", "a/b"} {
		if err := DockerUpdater(context.Background(), DockerOptions{Container: name, Directory: t.TempDir(), StateDirectory: t.TempDir(), Socket: "/var/run/docker.sock", ComposeDirectory: ""}); err == nil {
			t.Fatal("unsafe container selection accepted")
		}
	}
	if err := DockerUpdater(context.Background(), DockerOptions{Container: "piped", Directory: t.TempDir(), StateDirectory: t.TempDir(), Socket: "relative.sock", ComposeDirectory: ""}); err == nil {
		t.Fatal("nonlocal engine accepted")
	}
	if err := DockerUpdater(context.Background(), DockerOptions{Container: "piped", Directory: t.TempDir(), StateDirectory: t.TempDir(), Socket: filepath.Join(t.TempDir(), "missing.sock"), ComposeDirectory: ""}); err == nil {
		t.Fatal("missing engine accepted")
	}
}

func TestHostNetworkingAndExistingRecoveryConnectionsArePreserved(t *testing.T) {
	old := containerFixture(t, oldContainerID, "piped", "", false)
	old.NetworkSettings.Networks["host"] = map[string]json.RawMessage{}
	old.NetworkSettings.Networks["none"] = map[string]json.RawMessage{}
	endpoints := networkEndpoints(old)
	if len(endpoints) != 1 || endpoints["private"] == nil {
		t.Fatal("host/none networking acquired bridge endpoints", endpoints)
	}
	started := false
	d := dockerFixture(t, func(r *http.Request) (int, string) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/json"):
			if started {
				old.State.Running = true
			}
			return 200, encodeFixture(t, old)
		case strings.HasSuffix(r.URL.Path, "/start"):
			started = true
			return 204, ""
		default:
			t.Errorf("recovery reconnected an existing endpoint: %s %s", r.Method, r.URL)
			return 500, "unexpected"
		}
	})
	d.journal = dockerJournal{Old: oldContainerID, Nonce: strings.Repeat("1", 32), Networks: map[string]map[string]json.RawMessage{"private": endpoints["private"], "host": {}, "none": {}}}
	if err := os.WriteFile(d.pending, []byte("pending"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := d.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
}
