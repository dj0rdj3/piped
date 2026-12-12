package update

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"piped/internal/recovery"
)

type deploymentFixture struct {
	mu            sync.Mutex
	calls         []string
	fail          string
	recoveryFail  bool
	rollbackError error
	blocked       chan struct{}
	version       string
	afterHealthy  func()
}

func (f *deploymentFixture) call(name string) error {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.mu.Unlock()
	if name == f.fail || name == "rollback" && f.recoveryFail {
		return errors.New("private failure details")
	}
	if name == "prepare" && f.blocked != nil {
		<-f.blocked
	}
	return nil
}
func (f *deploymentFixture) Current(context.Context) (Metadata, error) {
	version := f.version
	if version == "" {
		version = "v1.0.0"
	}
	return Metadata{Version: version, Schema: strings.Repeat("a", 64)}, f.call("current")
}
func (f *deploymentFixture) Prepare(_ context.Context, r Release, m Metadata) error {
	if r.Version != "v1.0.1" || m.Version != "v1.0.0" {
		return errors.New("unexpected upgrade plan")
	}
	if err := f.call("prepare"); err != nil {
		return err
	}
	return nil
}
func (f *deploymentFixture) Stop(context.Context) error    { return f.call("stop") }
func (f *deploymentFixture) Backup(context.Context) error  { return f.call("backup") }
func (f *deploymentFixture) Abort(context.Context) error   { return f.call("abort") }
func (f *deploymentFixture) Replace(context.Context) error { return f.call("replace") }
func (f *deploymentFixture) Start(context.Context) error   { return f.call("start") }
func (f *deploymentFixture) Healthy(context.Context, string) error {
	if f.afterHealthy != nil {
		f.afterHealthy()
	}
	return f.call("healthy")
}
func (f *deploymentFixture) Rollback(ctx context.Context) error {
	if ctx.Err() != nil {
		return errors.New("recovery inherited cancellation")
	}
	if err := f.call("rollback"); err != nil {
		return err
	}
	return f.rollbackError
}

func TestCommittedUpdateFailureRetainsItsVersionAndBlocksFurtherUpdates(t *testing.T) {
	fixture := &deploymentFixture{fail: "healthy", rollbackError: recovery.ErrUpgradeCommitted}
	agent := newTestAgent(t, fixture)
	agent.status.Available = Release{Version: "v1.0.1"}
	agent.apply(context.Background(), Release{Version: "v1.0.1"})
	status := agent.snapshot()
	if status.Current != "v1.0.1" || status.Available.Version != "" || status.Phase != "failed" || !strings.Contains(status.Message, "update committed") || !strings.Contains(status.Message, "restart the updater") || !agent.closing {
		t.Fatal("committed update was reported as restored or eligible for a new update", status)
	}
	calls := append([]string(nil), fixture.calls...)
	if agent.start(context.Background(), "v1.0.1") {
		t.Fatal("unfinished committed cleanup admitted another update")
	}
	if err := agent.check(context.Background()); err != nil || !reflect.DeepEqual(calls, fixture.calls) || agent.snapshot() != status {
		t.Fatal("release polling replaced the committed recovery state", err, fixture.calls, agent.snapshot())
	}
}
func (f *deploymentFixture) Close() error { return f.call("close") }

func TestUpdateStateMachineKeepsRunningVersionUntilVerification(t *testing.T) {
	for _, failure := range []string{"", "current", "prepare", "stop", "backup", "replace", "start", "healthy", "recovery"} {
		t.Run(failure, func(t *testing.T) {
			fixture := &deploymentFixture{fail: failure}
			if failure == "recovery" {
				fixture.fail = "healthy"
				fixture.recoveryFail = true
			}
			agent := newTestAgent(t, fixture)
			agent.apply(context.Background(), Release{Version: "v1.0.1"})
			status := agent.snapshot()
			expected := "rolled_back"
			if failure == "" {
				expected = "complete"
			} else if failure == "current" || failure == "prepare" || failure == "recovery" {
				expected = "failed"
			}
			if status.Phase != expected || strings.Contains(status.Message, "private") {
				t.Fatalf("unsafe status: %+v", status)
			}
			switch failure {
			case "":
				if !reflect.DeepEqual(fixture.calls, []string{"current", "prepare", "stop", "backup", "replace", "start", "healthy"}) || status.Current != "v1.0.1" {
					t.Fatal(fixture.calls, status)
				}
			case "current":
				if !reflect.DeepEqual(fixture.calls, []string{"current"}) {
					t.Fatal(fixture.calls)
				}
			case "prepare":
				if !reflect.DeepEqual(fixture.calls, []string{"current", "prepare"}) {
					t.Fatal("stopped an unverified installation", fixture.calls)
				}
			default:
				if fixture.calls[len(fixture.calls)-1] != "rollback" {
					t.Fatal("did not recover", fixture.calls)
				}
			}
		})
	}
}

func TestAgentRejectsUnknownVersionsAndConcurrentRequests(t *testing.T) {
	fixture := &deploymentFixture{blocked: make(chan struct{})}
	agent := newTestAgent(t, fixture)
	agent.status.Available = Release{Version: "v1.0.1"}
	if agent.start(context.Background(), "") || agent.start(context.Background(), "v9.0.0") {
		t.Fatal("accepted unreviewed release")
	}
	if !agent.start(context.Background(), "v1.0.1") {
		t.Fatal("did not admit available release")
	}
	if agent.start(context.Background(), "v1.0.1") {
		t.Fatal("accepted duplicate update")
	}
	if err := agent.check(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(fixture.blocked)
	agent.wg.Wait()
	if agent.snapshot().Phase != "complete" || agent.busy {
		t.Fatal(agent.snapshot())
	}
}

func TestCheckpointFailureRecoversBeforeReplacementAndFutureReleasesRemainVisible(t *testing.T) {
	fixture := &deploymentFixture{fail: "backup"}
	agent := newTestAgent(t, fixture)
	agent.apply(context.Background(), Release{Version: "v1.0.1"})
	if status := agent.snapshot(); status.Phase != "rolled_back" {
		t.Fatal(status)
	}
	if !reflect.DeepEqual(fixture.calls, []string{"current", "prepare", "stop", "backup", "rollback"}) {
		t.Fatal("failed checkpoint reached replacement or skipped recovery", fixture.calls)
	}
	fixture.version = "v1.0.1"
	agent.progress("complete", "Updated successfully.")
	agent.checker.client = fixtureHTTP(t, func(*http.Request) (int, string) { return 200, `[{"tag_name":"v1.0.2"}]` })
	if err := agent.check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status := agent.snapshot(); status.Phase != "idle" || status.Available.Version != "v1.0.2" {
		t.Fatal("completed status hid the next update", status)
	}
}

func TestStaleRequestsCannotReinstallOrDowngradeTheRunningRelease(t *testing.T) {
	for _, current := range []string{"v1.0.1", "v1.0.2", "development"} {
		fixture := &deploymentFixture{version: current}
		agent := newTestAgent(t, fixture)
		agent.apply(context.Background(), Release{Version: "v1.0.1"})
		if agent.snapshot().Phase != "failed" || !reflect.DeepEqual(fixture.calls, []string{"current"}) {
			t.Fatal("stale or invalid release reached preparation", current, fixture.calls, agent.snapshot())
		}
	}
}

func TestLateReleaseChecksCannotOverwriteCompletedUpdateState(t *testing.T) {
	for _, outcome := range []string{"available", "unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			fixture := &deploymentFixture{}
			agent := newTestAgent(t, fixture)
			agent.status.Available = Release{Version: "v1.0.1"}
			entered, release := make(chan struct{}), make(chan struct{})
			agent.checker.client = fixtureHTTP(t, func(*http.Request) (int, string) {
				close(entered)
				<-release
				if outcome == "unavailable" {
					return 503, "unavailable"
				}
				return 200, `[{"tag_name":"v1.0.1"}]`
			})
			checked := make(chan error, 1)
			go func() { checked <- agent.check(context.Background()) }()
			<-entered
			if !agent.start(context.Background(), "v1.0.1") {
				t.Fatal("available update was not admitted")
			}
			agent.wg.Wait()
			close(release)
			if err := <-checked; err != nil {
				t.Fatal(err)
			}
			status := agent.snapshot()
			if status.Phase != "complete" || status.Current != "v1.0.1" || status.Available.Version != "" {
				t.Fatal("late metadata resurrected an already installed update", status)
			}
		})
	}
}

func TestAgentHTTPValidatesBoundedRequestsAndReportsStatus(t *testing.T) {
	fixture := &deploymentFixture{}
	agent := newTestAgent(t, fixture)
	agent.checker.client = fixtureHTTP(t, func(*http.Request) (int, string) { return 200, `[{"tag_name":"v1.0.1"}]` })
	handler := agent.handler(context.Background())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("GET", "/status", nil))
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"version":"v1.0.1"`) {
		t.Fatal(response.Code, response.Body.String())
	}
	for _, body := range []string{"{", `{"version":"v1.0.1","url":"https://evil.example"}`, `{"version":"v1.0.1"} {}`, strings.Repeat(" ", 1025)} {
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("POST", "/start", strings.NewReader(body)))
		if response.Code != 400 {
			t.Fatal("accepted invalid update", response.Code)
		}
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("POST", "/start", strings.NewReader(`{"version":"v9.0.0"}`)))
	if response.Code != 409 {
		t.Fatal(response.Code)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("POST", "/start", strings.NewReader(`{"version":"v1.0.1"}`)))
	if response.Code != 202 {
		t.Fatal(response.Code)
	}
	agent.wg.Wait()
	fixture.fail = "current"
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("GET", "/status", nil))
	if response.Code != 503 || strings.Contains(response.Body.String(), "private") {
		t.Fatal(response.Code, response.Body.String())
	}
	fixture.fail = ""
	agent.checker.checked = time.Time{}
	agent.checker.client = fixtureHTTP(t, func(*http.Request) (int, string) { return 500, "error" })
	if err := agent.check(context.Background()); err == nil {
		t.Fatal("release failures ignored")
	}
}

func TestPrivateSocketLifecycleExcludesOtherUpdaters(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fixture := &deploymentFixture{}
	agent := newTestAgent(t, fixture)
	agent.checker.client = fixtureHTTP(t, func(*http.Request) (int, string) { return 200, `[]` })
	done := make(chan error, 1)
	go func() { done <- agent.serveTarget(ctx, directory, func() error { return nil }) }()
	client := NewClient(directory, "development")
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, err := client.Status(context.Background())
		if err == nil && status.Managed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("updater did not bind socket", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	info, err := os.Stat(socketPath(directory))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	if err := newTestAgent(t, &deploymentFixture{}).serveTarget(context.Background(), directory, func() error { return nil }); err == nil {
		t.Fatal("second updater stole active socket")
	}
	if err := client.Start(context.Background(), "v9.0.0"); err == nil {
		t.Fatal("unknown version admitted")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(socketPath(directory)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("socket not cleaned", err)
	}
	for _, scenario := range []string{"missing", "public", "occupied", "symlink-lock", "start-failure"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "missing":
				dir = filepath.Join(dir, "missing")
			case "public":
				if err := os.Chmod(dir, 0755); err != nil {
					t.Fatal(err)
				}
			case "occupied":
				if err := os.WriteFile(socketPath(dir), []byte("do not replace"), 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink-lock":
				if err := os.Symlink("/dev/null", filepath.Join(dir, ".piped-update.lock")); err != nil {
					t.Fatal(err)
				}
			}
			err := newTestAgent(t, &deploymentFixture{}).serveTarget(context.Background(), dir, func() error { return errors.New("startup failure") })
			if err == nil {
				t.Fatal("unsafe updater startup accepted")
			}
		})
	}
}

func TestOperatorDataDirectorySymlinksRetainPrivateSocketBehavior(t *testing.T) {
	directory := privateDirectory(t)
	link := filepath.Join(privateDirectory(t), "data")
	if err := os.Symlink(directory, link); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := newTestAgent(t, &deploymentFixture{}).serveTarget(ctx, link, func() error { cancel(); return nil }); err != nil {
		t.Fatal("configured private directory symlink was rejected", err)
	}
}
