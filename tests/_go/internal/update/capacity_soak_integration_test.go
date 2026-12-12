package update

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"piped/internal/execution"
	"piped/internal/store"
)

// Exercise the real SSH transport without spawning hundreds of local shells.
// Real PTY/sudo/process-group behavior has separate OS integration regressions.
type capacitySSH struct {
	listener      net.Listener
	signer        ssh.Signer
	ctx           context.Context
	stop          context.CancelFunc
	workers       sync.WaitGroup
	mu            sync.Mutex
	connections   []net.Conn
	begin         chan struct{}
	admitted      atomic.Int64
	authenticated atomic.Int64
	active        atomic.Int64
	peak          atomic.Int64
	failure       chan error
}

func capacitySSHFixture(t *testing.T) *capacitySSH {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	fixture := &capacitySSH{listener: listener, signer: signer, ctx: ctx, stop: stop, begin: make(chan struct{}), failure: make(chan error, 1)}
	configuration := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		fixture.authenticated.Add(1)
		if string(password) != "fixture-ssh-secret" {
			return nil, errors.New("synthetic authentication rejected")
		}
		return nil, nil
	}}
	configuration.AddHostKey(signer)
	fixture.workers.Go(func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			fixture.mu.Lock()
			fixture.connections = append(fixture.connections, connection)
			fixture.mu.Unlock()
			fixture.workers.Go(func() {
				defer connection.Close()
				server, channels, requests, err := ssh.NewServerConn(connection, configuration)
				if err != nil {
					return
				}
				defer server.Close()
				fixture.workers.Go(func() { ssh.DiscardRequests(requests) })
				for incoming := range channels {
					if incoming.ChannelType() != "session" {
						incoming.Reject(ssh.UnknownChannelType, "session required")
						continue
					}
					channel, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					fixture.workers.Go(func() { fixture.serve(channel, requests) })
				}
			})
		}
	})
	t.Cleanup(func() {
		stop()
		listener.Close()
		fixture.mu.Lock()
		for _, connection := range fixture.connections {
			connection.Close()
		}
		fixture.mu.Unlock()
		fixture.workers.Wait()
		select {
		case err := <-fixture.failure:
			t.Error(err)
		default:
		}
	})
	return fixture
}

var capacityMarker = regexp.MustCompile(`piped-[a-f0-9]{32}`)

func (fixture *capacitySSH) serve(channel ssh.Channel, requests <-chan *ssh.Request) {
	defer channel.Close()
	for request := range requests {
		if request.Type == "pty-req" {
			request.Reply(true, nil)
			continue
		}
		if request.Type != "exec" {
			request.Reply(false, nil)
			continue
		}
		var command struct{ Command string }
		if ssh.Unmarshal(request.Payload, &command) != nil {
			request.Reply(false, nil)
			return
		}
		if strings.HasPrefix(command.Command, "kill -KILL -- -") {
			request.Reply(true, nil)
			channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
			return
		}
		marker := capacityMarker.FindString(command.Command)
		if marker == "" || !strings.Contains(command.Command, "synthetic-soak") {
			select {
			case fixture.failure <- errors.New("soak fixture received an unexpected SSH execution"):
			default:
			}
			request.Reply(false, nil)
			return
		}
		request.Reply(true, nil)
		if strings.Contains(command.Command, "soak-secret-value") {
			select {
			case fixture.failure <- errors.New("job secret entered SSH command arguments"):
			default:
			}
			return
		}
		if _, err := io.WriteString(channel, "\x1e"+marker+":ready\x1f"); err != nil {
			return
		}
		frames := bufio.NewReader(io.LimitReader(channel, 1024))
		name, nameErr := frames.ReadString('\n')
		count, countErr := frames.ReadString('\n')
		encoded, valueErr := frames.ReadString('\n')
		secret, decodeErr := base64.StdEncoding.DecodeString(strings.TrimSuffix(encoded, "\n"))
		if nameErr != nil || countErr != nil || valueErr != nil || decodeErr != nil || name != "SOAK_SECRET\n" || count != "1\n" || string(secret) != "soak-secret-value" {
			select {
			case fixture.failure <- errors.New("echo-free job secret bootstrap did not match its declared fixture"):
			default:
			}
			return
		}
		clear(secret)
		if _, err := io.WriteString(channel, "\x1e"+marker+":4242\x1f"); err != nil {
			return
		}
		fixture.admitted.Add(1)
		active := fixture.active.Add(1)
		defer fixture.active.Add(-1)
		for {
			peak := fixture.peak.Load()
			if active <= peak || fixture.peak.CompareAndSwap(peak, active) {
				break
			}
		}
		select {
		case <-fixture.begin:
		case <-fixture.ctx.Done():
			return
		}
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for range 100 {
			select {
			case <-fixture.ctx.Done():
				return
			case <-ticker.C:
			}
			// Split a named job secret across packets. The production masking
			// pipeline must retain every public byte and redact every occurrence.
			if _, err := io.WriteString(channel, "synthetic-soak soak-"); err != nil {
				return
			}
			if _, err := io.WriteString(channel, "secret-value \u2603\n"); err != nil {
				return
			}
		}
		channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
		return
	}
}

type capacityHTTP struct {
	t       *testing.T
	ctx     context.Context
	origin  string
	token   string
	session string
	client  *http.Client
	maximum time.Duration
}

func (api *capacityHTTP) request(method, path string, input, output any, session bool) int {
	api.t.Helper()
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			api.t.Fatal(err)
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(api.ctx, method, api.origin+path, body)
	if err != nil {
		api.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", api.origin)
	request.Header.Set("X-Piped-Request", "1")
	if session {
		request.AddCookie(&http.Cookie{Name: "piped_session", Value: api.session})
	} else if api.token != "" {
		request.Header.Set("Authorization", "Bearer "+api.token)
	}
	started := time.Now()
	response, err := api.client.Do(request)
	if err != nil {
		api.t.Fatalf("owned soak request %s failed: %v", path, err)
	}
	defer response.Body.Close()
	api.maximum = max(api.maximum, time.Since(started))
	if response.StatusCode >= 200 && response.StatusCode < 300 && output != nil {
		if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(output); err != nil {
			api.t.Fatalf("owned soak response %s could not be decoded", path)
		}
	} else {
		io.Copy(io.Discard, io.LimitReader(response.Body, 4<<20))
	}
	return response.StatusCode
}

func (api *capacityHTTP) require(method, path string, input, output any, status int) {
	api.t.Helper()
	if actual := api.request(method, path, input, output, !strings.HasPrefix(path, "/api/v1/")); actual != status {
		api.t.Fatalf("owned soak endpoint %s returned %d, expected %d", path, actual, status)
	}
}

func TestSupportedWorkloadCapacitySoak(t *testing.T) {
	if os.Getenv("PIPED_CAPACITY_SOAK_TESTS") != "1" {
		t.Skip("set PIPED_CAPACITY_SOAK_TESTS=1 for the supported-workload soak")
	}
	seconds := 300
	if value := os.Getenv("PIPED_CAPACITY_SOAK_SECONDS"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 60 || parsed > 3600 {
			t.Fatal("soak duration must be 60-3600 seconds")
		}
		seconds = parsed
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second+4*time.Minute)
	defer cancel()
	fixture := capacitySSHFixture(t)
	binary := buildReleaseFixture(t, "development")
	listen := "127.0.0.1:" + loopbackFixturePort(t)
	origin := "http://" + listen
	directory, configuration, session := initializedDataFixture(t, listen, origin)
	configuration = bytes.ReplaceAll(configuration, []byte("PIPED_PLUGIN_DIRECTORY=/var/lib/piped/plugins"), []byte("PIPED_PLUGIN_DIRECTORY="))
	configuration = bytes.ReplaceAll(configuration, []byte("PIPED_PLUGIN_DATA_DIRECTORY=/var/lib/piped/plugin-data"), []byte("PIPED_PLUGIN_DATA_DIRECTORY="))
	if err := os.WriteFile(filepath.Join(directory, ".env"), configuration, 0600); err != nil {
		t.Fatal(err)
	}
	clear(configuration)
	command := exec.CommandContext(ctx, binary)
	command.Env = append(os.Environ(), "PIPED_ENV_FILE="+filepath.Join(directory, ".env"), "PIPED_CONTAINER=0", "GOMEMLIMIT=768MiB", "GOMAXPROCS=2")
	var logs bytes.Buffer
	command.Stdout, command.Stderr = &logs, &logs
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	joined := false
	defer func() {
		if !joined {
			command.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(45 * time.Second):
				command.Process.Kill()
				<-done
			}
		}
	}()
	if err := waitReady(ctx, func() bool { return Healthcheck(ctx, listen, "development") == nil }); err != nil {
		t.Fatal("owned soak app did not become ready", err)
	}
	api := &capacityHTTP{t: t, ctx: ctx, origin: origin, session: session, client: healthClient()}
	var key struct {
		Key struct {
			ID string `json:"id"`
		} `json:"key"`
		Token string `json:"token"`
	}
	if status := api.request("POST", "/api/api-keys", map[string]any{"name": "Isolated capacity soak", "scopes": []string{"runs:read", "jobs:read"}, "expires_in_hours": 1, "current_password": "fixture-update-password"}, &key, true); status != 201 || key.Token == "" {
		t.Fatal("owned soak key could not be issued")
	}
	api.token = key.Token
	defer func() {
		if key.Key.ID == "" {
			return
		}
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		scoped := *api
		scoped.ctx = cleanup
		if status := scoped.request("DELETE", "/api/api-keys/"+key.Key.ID, map[string]string{"current_password": "fixture-update-password"}, nil, true); status != 204 {
			t.Error("owned soak key was not revoked")
		}
	}()
	port := fixture.listener.Addr().(*net.TCPAddr).Port
	hostIDs := make([]string, 100)
	for index := range hostIDs {
		var result struct {
			Host store.Host `json:"host"`
		}
		api.require("POST", "/api/hosts", map[string]any{"name": fmt.Sprintf("Capacity host %03d", index), "address": "127.0.0.1", "port": port, "username": "fixture", "password": "fixture-ssh-secret", "run_as_sudo": false, "tags": []string{}, "version": 0}, &result, 201)
		if result.Host.ID == "" {
			t.Fatal("synthetic host was not created")
		}
		hostIDs[index] = result.Host.ID
	}
	jobs := make([]store.Job, 10)
	for index := range jobs {
		var result struct {
			Job store.Job `json:"job"`
		}
		api.require("POST", "/api/jobs", map[string]any{"name": fmt.Sprintf("Capacity job %02d", index), "script": "printf synthetic-soak", "host_ids": hostIDs[index*10 : (index+1)*10], "host_tags": []string{}, "excluded_host_ids": []string{}, "execution_mode": "parallel", "stop_on_failure": false, "run_as_sudo": false, "notification_target_ids": []string{}, "secrets": []map[string]string{{"name": "SOAK_SECRET", "value": "soak-secret-value"}}, "version": 0}, &result, 201)
		if result.Job.ID == "" {
			t.Fatal("synthetic job was not created")
		}
		jobs[index] = result.Job
	}
	started := time.Now()
	rounds := 0
	approved := false
	authenticationLoad := false
	maximumRuntime := 0
	var firstRun store.Run
	firstRequest := ""
	expected := bytes.Repeat([]byte("synthetic-soak [REDACTED] \u2603\n"), 100)
	deadline := started.Add(time.Duration(seconds) * time.Second)
	for time.Now().Before(deadline) {
		runs := make([]store.Run, 10)
		for index, job := range jobs {
			requestID := fmt.Sprintf("capacity-%d-%d", rounds, index)
			var result struct {
				Run store.Run `json:"run"`
			}
			api.require("POST", "/api/jobs/"+job.ID+"/run", map[string]any{"version": job.Version, "request_id": requestID}, &result, 201)
			runs[index] = result.Run
			if rounds == 0 && index == 0 {
				firstRun = result.Run
				firstRequest = requestID
			}
		}
		roundDeadline := time.Now().Add(40 * time.Second)
		for {
			complete := 0
			for index, run := range runs {
				var view execution.RunView
				api.require("GET", "/api/runs/"+run.ID, nil, &view, 200)
				if view.Run.FinishedAt != 0 {
					if view.Run.Status != "succeeded" {
						t.Fatalf("supported workload produced a non-successful run: %s", view.Run.Status)
					}
					complete++
					runs[index] = view.Run
					continue
				}
				for _, key := range view.HostKeys {
					if !approved && fixture.authenticated.Load() != 0 {
						t.Fatal("SSH authenticated before host-key approval")
					}
					approved = true
					status := api.request("POST", "/api/runs/"+run.ID+"/hosts/"+key.HostID+"/host-key", map[string]any{"fingerprint": key.Fingerprint, "accept": true}, nil, true)
					if status != 204 && status != 409 {
						t.Fatalf("owned SSH approval failed with HTTP %d", status)
					}
				}
			}
			if rounds == 0 && fixture.admitted.Load() >= 100 && !authenticationLoad {
				close(fixture.begin)
				authenticationLoad = true
				var work sync.WaitGroup
				// Two real Argon2id logins overlap active SSH sessions. Keep authentication
				// rate limits unchanged and issue no additional login burst during the soak.
				statuses := make(chan int, 2)
				for range 2 {
					work.Go(func() {
						local := *api
						local.maximum = 0
						statuses <- local.request("POST", "/api/auth/login", map[string]string{"username": "update-fixture", "password": "fixture-update-password"}, nil, true)
					})
				}
				work.Wait()
				close(statuses)
				for status := range statuses {
					if status != 200 {
						t.Fatalf("bounded authentication load failed: HTTP %d", status)
					}
				}
			}
			var runtime execution.RuntimeStatus
			api.require("GET", "/api/runtime", nil, &runtime, 200)
			maximumRuntime = max(maximumRuntime, runtime.ActiveScripts)
			if runtime.OwnershipLost || runtime.RetryingPersistence != 0 || runtime.CapacityLimited {
				t.Fatal("supported workload lost ownership, persistence or capacity")
			}
			if complete == len(runs) {
				break
			}
			if time.Now().After(roundDeadline) {
				t.Fatal("supported workload did not drain within its bounded round")
			}
			time.Sleep(100 * time.Millisecond)
		}
		for _, run := range runs {
			for _, host := range run.Hosts {
				var restored []byte
				cursor := int64(0)
				for {
					var page execution.OutputPage
					api.require("GET", fmt.Sprintf("/api/runs/%s/hosts/%s/output?after=%d", run.ID, host.HostID, cursor), nil, &page, 200)
					if len(page.Chunks) == 0 {
						break
					}
					for _, chunk := range page.Chunks {
						if chunk.ID <= cursor {
							t.Fatal("history cursor replayed output")
						}
						cursor = chunk.ID
						restored = append(restored, chunk.Data...)
					}
				}
				if !bytes.Equal(restored, expected) {
					t.Fatalf("supported workload lost or failed to redact output: got %d bytes, expected %d", len(restored), len(expected))
				}
			}
		}
		// Exercise scoped production-key reads at a bounded cadence, preserving the
		// production bearer limiter instead of bypassing it for the workload harness.
		var runtime execution.RuntimeStatus
		api.require("GET", "/api/v1/runtime", nil, &runtime, 200)
		rounds++
	}
	if rounds < 2 || fixture.peak.Load() < 100 || !approved || !authenticationLoad {
		t.Fatal("supported workload was not actually reached", rounds, fixture.peak.Load())
	}
	var retry struct {
		Run store.Run `json:"run"`
	}
	api.require("POST", "/api/jobs/"+jobs[0].ID+"/run", map[string]any{"version": jobs[0].Version, "request_id": firstRequest}, &retry, 201)
	if retry.Run.ID != firstRun.ID || fixture.admitted.Load() != int64(rounds*100) {
		t.Fatal("durable admission retry reran scripts")
	}
	// Revoke before stopping, then clear the deferred credential fields.
	if status := api.request("DELETE", "/api/api-keys/"+key.Key.ID, map[string]string{"current_password": "fixture-update-password"}, nil, true); status != 204 {
		t.Fatal("owned soak key revocation failed")
	}
	key.Key.ID = ""
	api.token = ""
	key.Token = ""
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal("supported workload did not stop gracefully", err)
	}
	joined = true
	usage := command.ProcessState.SysUsage().(*syscall.Rusage)
	if usage.Maxrss > 1024*1024 {
		t.Fatalf("supported workload exceeded the proposed one-GiB application limit: %d KiB", usage.Maxrss)
	}
	contents, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := sha256.Sum256(contents)
	report := map[string]any{"duration_seconds": time.Since(started).Seconds(), "requested_seconds": seconds, "rounds": rounds, "inventory_hosts": 100, "simultaneous_jobs": 10, "peak_ssh_scripts": fixture.peak.Load(), "peak_runtime_scripts_observed": maximumRuntime, "completed_host_scripts": rounds * 100, "output_bytes_verified": rounds * 100 * len(expected), "max_rss_kib": usage.Maxrss, "cpu_user_seconds": command.ProcessState.UserTime().Seconds(), "cpu_system_seconds": command.ProcessState.SystemTime().Seconds(), "max_http_headers_latency_ms": float64(api.maximum) / float64(time.Millisecond), "binary_sha256": hex.EncodeToString(fingerprint[:]), "go_memory_limit": "768MiB", "go_max_procs": 2, "filesystem": "private temporary test directory; no physical HDD claim", "checks": []string{"real production binary", "real browser-session HTTP and scoped production-key reads", "real SSH handshakes and transport", "host-key approval before authentication", "job-secret masking across packet boundaries and echo-free bootstrap", "complete retained output for every host", "idempotent retries never rerun scripts", "two simultaneous Argon2id logins", "graceful shutdown; no OOM"}}
	destination := filepath.Join("..", "..", "test-results", "capacity-soak.json")
	if selected := os.Getenv("PIPED_CAPACITY_REPORT"); selected != "" {
		destination = selected
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, append(encoded, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}
