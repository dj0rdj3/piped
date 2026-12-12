package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"piped/internal/recovery"
)

const helperOldID = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
const helperNewID = "7777777777777777777777777777777777777777777777777777777777777777"
const helperWorkerID = "9999999999999999999999999999999999999999999999999999999999999999"

type companionEngine struct {
	mu                 sync.Mutex
	containers         map[string]containerInfo
	calls              []string
	failure            string
	responses          map[string]string
	workerStarted      chan struct{}
	checkpoint         recovery.UpgradeStatus
	execution          []string
	executionContainer string
}

func companionFixture(t *testing.T) (*dockerDeployment, *companionEngine) {
	t.Helper()
	data, state := privateDirectory(t), privateDirectory(t)
	app := containerFixture(t, oldContainerID, "piped", "", true)
	app.Image = composeOldImage
	helper := containerFixture(t, helperOldID, "piped-updater", "", true)
	helper.Image = composeOldImage
	helper.Mounts = []containerMount{{Type: "bind", Source: state, Destination: state}}
	helper.Config["User"] = json.RawMessage(`"1001:1002"`)
	helper.Config["Cmd"] = json.RawMessage(`["updater","--container","piped"]`)
	helper.HostConfig["GroupAdd"] = json.RawMessage(`["999"]`)
	helper.HostConfig["CapDrop"] = json.RawMessage(`["ALL"]`)
	helper.HostConfig["SecurityOpt"] = json.RawMessage(`["no-new-privileges:true"]`)
	helper.HostConfig["Binds"] = json.RawMessage(`["/fixture/data:/var/lib/piped","/fixture/engine.sock:/var/run/docker.sock","/fixture/project:/fixture/project"]`)
	e := &companionEngine{containers: map[string]containerInfo{oldContainerID: app, helperOldID: helper}, workerStarted: make(chan struct{}, 1)}
	d := dockerFixture(t, func(r *http.Request) (int, string) {
		e.mu.Lock()
		defer e.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/v1.57")
		key := r.Method + " " + path
		e.calls = append(e.calls, key)
		if body, ok := e.responses[key]; ok {
			return 200, body
		}
		if e.failure == key {
			return 503, "controlled engine failure"
		}
		if path == "/version" {
			return 200, `{"ApiVersion":"1.57"}`
		}
		if strings.HasPrefix(path, "/images/") {
			if path == "/images/create" {
				return 200, `{"status":"local fixture"}`
			}
			id, digest := imageID, composeNewDigest
			if path == "/images/"+composeOldImage+"/json" {
				id, digest = composeOldImage, composeOldDigest
			}
			return 200, encodeFixture(t, map[string]any{"Id": id, "RepoDigests": []string{digest}})
		}
		if path == "/containers/create" {
			var config map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&config); err != nil {
				t.Error(err)
				return 400, "invalid fixture request"
			}
			name := r.URL.Query().Get("name")
			id := newContainerID
			switch {
			case strings.HasPrefix(name, "piped-update-check-"):
				id = candidateContainerID
			case strings.HasPrefix(name, "piped-update-handoff-"):
				id = helperWorkerID
			case strings.HasPrefix(name, "piped-update-maintenance-"):
				id = strings.Repeat("f", 64)
			case name == "piped-updater":
				id = helperNewID
			}
			info := containerFixture(t, id, name, "", false)
			info.State.Status = "created"
			info.Config = config
			if id == helperNewID || id == helperWorkerID {
				info.Mounts = []containerMount{{Type: "bind", Source: state, Destination: state}}
			}
			if err := json.Unmarshal(config["Image"], &info.Image); err != nil {
				t.Error(err)
			}
			if host := config["HostConfig"]; host != nil {
				if err := json.Unmarshal(host, &info.HostConfig); err != nil {
					t.Error(err)
				}
			}
			e.containers[id] = info
			return 201, encodeFixture(t, map[string]string{"Id": id})
		}
		if strings.HasPrefix(path, "/containers/") {
			rest := strings.TrimPrefix(path, "/containers/")
			name, action, _ := strings.Cut(rest, "/")
			var info containerInfo
			found := false
			for _, candidate := range e.containers {
				if candidate.ID == name || strings.TrimPrefix(candidate.Name, "/") == name {
					info, found = candidate, true
					break
				}
			}
			if !found {
				return 404, "absent"
			}
			switch {
			case action == "json":
				return 200, encodeFixture(t, info)
			case action == "archive":
				version := "v1.0.0"
				if info.Image == imageID {
					version = "v1.0.1"
				}
				return 200, archiveMetadata(t, Metadata{Version: version, Schema: strings.Repeat("a", 64)})
			case action == "logs":
				return 200, string(maintenanceFrame(1, []byte(encodeFixture(t, e.checkpoint))))
			case action == "exec":
				var input struct {
					Cmd                          []string
					Privileged, Tty, AttachStdin bool
				}
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Fatal(err)
				}
				if input.Privileged || input.Tty || input.AttachStdin || len(input.Cmd) < 2 || input.Cmd[0] != "/usr/local/bin/piped" {
					t.Fatal("maintenance exec expanded privilege", input)
				}
				e.execution, e.executionContainer = input.Cmd, info.ID
				return 201, `{"Id":"` + strings.Repeat("5", 64) + `"}`
			case r.Method == "DELETE":
				delete(e.containers, info.ID)
			case action == "stop":
				info.State.Running = false
				info.State.Status = "exited"
				e.containers[info.ID] = info
			case action == "start":
				info.State.Running = true
				info.State.Status = "running"
				info.State.StartedAt = "2020-01-01T00:00:00Z"
				if strings.HasPrefix(info.Name, "/piped-update-maintenance-") {
					var arguments []string
					if err := json.Unmarshal(info.Config["Cmd"], &arguments); err != nil {
						t.Fatal(err)
					}
					if len(arguments) < 3 || arguments[0] != "update-checkpoint" || arguments[1] != "--action" {
						t.Fatal("maintenance used an unexpected command", arguments)
					}
					info.State.Running, info.State.Status = false, "exited"
					switch arguments[2] {
					case "prepare":
						if len(arguments) != 7 || arguments[3] != "--target-version" || arguments[4] != "v1.0.1" || arguments[5] != "--target-schema" || arguments[6] != strings.Repeat("a", 64) {
							t.Fatal("maintenance lost its verified release metadata", arguments)
						}
						e.checkpoint = recovery.UpgradeStatus{ID: strings.Repeat("4", 64), Phase: "ready", Source: "v1.0.0", Target: "v1.0.1", SourceSchema: strings.Repeat("a", 64), TargetSchema: strings.Repeat("a", 64)}
					case "status":
					case "rollback-intent":
						if e.checkpoint.Phase == "committed" {
							info.State.ExitCode = 1
						} else if e.checkpoint.Phase == "ready" {
							e.checkpoint.Phase = "rollback_pending"
						}
					case "restore":
						if e.checkpoint.Phase == "committed" {
							info.State.ExitCode = 1
						} else {
							e.checkpoint.Phase = "restored"
						}
					default:
						t.Fatal("unsupported maintenance operation", arguments)
					}
				}
				e.containers[info.ID] = info
				if info.ID == helperWorkerID {
					select {
					case e.workerStarted <- struct{}{}:
					default:
					}
				}
			case action == "rename":
				info.Name = "/" + r.URL.Query().Get("name")
				e.containers[info.ID] = info
			default:
				t.Error("unexpected container operation", key)
				return 500, "unexpected"
			}
			return 204, ""
		}
		if strings.HasPrefix(path, "/networks/") {
			return 200, `{}`
		}
		if path == "/exec/"+strings.Repeat("5", 64)+"/start" {
			if len(e.execution) == 4 && e.execution[1] == "update-checkpoint" && e.execution[2] == "--action" && e.execution[3] == "commit" {
				if e.checkpoint.Phase == "restored" {
					e.checkpoint.Phase = "rolled_back"
				} else if e.checkpoint.Phase == "ready" || e.checkpoint.Phase == "committed" {
					e.checkpoint.Phase = "committed"
				} else {
					return 500, "invalid checkpoint commit phase"
				}
			} else if len(e.execution) != 2 || e.execution[1] != "healthcheck" {
				t.Fatal("unsupported maintenance execution", e.execution)
			}
			return 200, string(maintenanceFrame(1, nil))
		}
		if path == "/exec/"+strings.Repeat("5", 64)+"/json" {
			return 200, encodeFixture(t, map[string]any{"ContainerID": e.executionContainer, "Running": false, "ExitCode": 0})
		}
		t.Error("unexpected engine operation", key)
		return 500, "unexpected"
	})
	d.pending = filepath.Join(state, "update.json")
	d.options = DockerOptions{Container: "piped", Directory: data, StateDirectory: state, Socket: "/var/run/docker.sock", Companion: "piped-updater"}
	return d, e
}

func (e *companionEngine) current(name string) (containerInfo, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, info := range e.containers {
		if info.ID == name || strings.TrimPrefix(info.Name, "/") == name {
			return info, true
		}
	}
	return containerInfo{}, false
}

func helperProbeFixture(t *testing.T, d *dockerDeployment, e *companionEngine) {
	t.Helper()
	listener, err := net.Listen("unix", socketPath(d.options.Directory))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info, ok := e.current("piped-updater")
		if !ok || !info.State.Running {
			w.WriteHeader(503)
			return
		}
		version := "v1.0.0"
		if info.Image == imageID {
			version = "v1.0.1"
		}
		var journal dockerJournal
		if err := readUpdateState(filepath.Dir(d.pending), "update.json", &journal); err != nil {
			t.Error(err)
			w.WriteHeader(503)
			return
		}
		if err := writeUpdateState(filepath.Dir(d.pending), "companion-ready.json", handoffReady{Nonce: journal.Nonce, Container: info.ID, Version: version}); err != nil {
			t.Error(err)
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, `{"version":"`+version+`"}`)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
}

func preparePair(t *testing.T, d *dockerDeployment) {
	t.Helper()
	if err := d.Prepare(preparedFixtureContext(t, context.Background(), d, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Backup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Replace(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCompanionWorkerCompletesOrRollsBackTheWholeUpdate(t *testing.T) {
	previous := Version
	Version = "v1.0.0"
	t.Cleanup(func() { Version = previous })
	for _, rollback := range []bool{false, true} {
		name := "success"
		if rollback {
			name = "companion-start-failure"
		}
		t.Run(name, func(t *testing.T) {
			d, e := companionFixture(t)
			helperProbeFixture(t, d, e)
			preparePair(t, d)
			if rollback {
				e.failure = "POST /containers/" + helperNewID + "/start"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			ready := make(chan error, 1)
			go func() { ready <- d.Healthy(ctx, "v1.0.1") }()
			select {
			case <-e.workerStarted:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			worker := &dockerDeployment{name: d.name, options: d.options, pending: d.pending, client: d.client}
			worker.options.Handoff = d.journal.Nonce
			if err := worker.runHandoff(ctx); err != nil {
				t.Fatal("independent worker failed", err)
			}
			if err := <-ready; !errors.Is(err, errHandoff) {
				t.Fatal("original agent retained update ownership", err)
			}
			app, _ := e.current("piped")
			helper, _ := e.current("piped-updater")
			expectedApp, expectedHelper := newContainerID, helperNewID
			phase := "complete"
			if rollback {
				expectedApp, expectedHelper, phase = oldContainerID, helperOldID, "rolled_back"
			}
			if app.ID != expectedApp || helper.ID != expectedHelper || !app.State.Running || !helper.State.Running {
				t.Fatal("application and companion did not converge together", app.ID, helper.ID)
			}
			if _, ok := e.current(helperWorkerID); ok {
				t.Fatal("temporary worker was retained")
			}
			var result handoffResult
			if err := readUpdateState(filepath.Dir(d.pending), "result.json", &result); err != nil || result.Status.Phase != phase {
				t.Fatal("durable UI result missing", result, err)
			}
			if _, err := os.Stat(d.pending); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("completed update retained active journal", err)
			}
			if !rollback {
				for _, id := range []string{oldContainerID, helperOldID} {
					if _, ok := e.current(id); ok {
						t.Fatal("committed update retained old container", id)
					}
				}
				for key, want := range map[string]string{"User": `"1001:1002"`} {
					if string(helper.Config[key]) != want {
						t.Fatal("companion identity changed", key)
					}
				}
				if string(helper.HostConfig["GroupAdd"]) != `["999"]` || string(helper.HostConfig["CapDrop"]) != `["ALL"]` || !bytes.Contains(helper.HostConfig["Binds"], []byte("/fixture/project")) {
					t.Fatal("companion access or container defenses changed")
				}
			}
		})
	}
}

func TestDockerReplacementPreservesAssignedPortsAndPublishedAddresses(t *testing.T) {
	info := containerInfo{HostConfig: map[string]json.RawMessage{"PortBindings": json.RawMessage(`{"8080/tcp":[{"HostIp":"127.0.0.1","HostPort":""}]}`), "PublishAllPorts": json.RawMessage(`true`)}}
	info.NetworkSettings.Ports = map[string][]containerPortBinding{"8080/tcp": {{HostIP: "127.0.0.1", HostPort: "32841"}}, "9090/tcp": {{HostIP: "::1", HostPort: "32842"}}, "9000/tcp": nil}
	host, err := preservedHostConfig(info)
	if err != nil {
		t.Fatal(err)
	}
	var ports map[string][]containerPortBinding
	if err := json.Unmarshal(host["PortBindings"], &ports); err != nil {
		t.Fatal(err)
	}
	if len(ports["8080/tcp"]) != 1 || ports["8080/tcp"][0].HostPort != "32841" || ports["8080/tcp"][0].HostIP != "127.0.0.1" || ports["9090/tcp"][0].HostPort != "32842" || ports["9090/tcp"][0].HostIP != "::1" || string(host["PublishAllPorts"]) != "false" {
		t.Fatal("replacement reallocated or exposed host ports", host)
	}
	if !bytes.Contains(info.HostConfig["PortBindings"], []byte(`"HostPort":""`)) {
		t.Fatal("inspect snapshot was modified")
	}
}

func TestUnstablePortMappingsAreRefusedBeforeStoppingTheApp(t *testing.T) {
	for _, requested := range []string{"", "0", "5000-5100"} {
		d, e := companionFixture(t)
		info := e.containers[oldContainerID]
		info.HostConfig["PortBindings"] = json.RawMessage(`{"8080/tcp":[{"HostIp":"127.0.0.1","HostPort":"` + requested + `"}]}`)
		info.NetworkSettings.Ports = map[string][]containerPortBinding{"8080/tcp": {{HostIP: "127.0.0.1", HostPort: "32841"}}}
		e.containers[oldContainerID] = info
		if err := d.Prepare(preparedFixtureContext(t, context.Background(), d, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err == nil {
			t.Fatal("unstable rollback mapping was accepted", requested)
		}
		app, _ := e.current("piped")
		if !app.State.Running {
			t.Fatal("unsafe port configuration stopped the app")
		}
	}
	info := containerInfo{HostConfig: map[string]json.RawMessage{"PortBindings": json.RawMessage(`{"8080/tcp":[{"HostIp":"","HostPort":"32841"}]}`)}}
	info.NetworkSettings.Ports = map[string][]containerPortBinding{"8080/tcp": {{HostIP: "127.0.0.1", HostPort: "32841"}, {HostIP: "::1", HostPort: "32841"}}}
	if err := requireStablePorts(info); err != nil {
		t.Fatal("fixed published ports were refused", err)
	}
	info.HostConfig["PortBindings"] = json.RawMessage(`[]`)
	if err := requireStablePorts(info); err == nil {
		t.Fatal("malformed published ports were accepted")
	}
}
