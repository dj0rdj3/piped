package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"piped/internal/auth"
	"piped/internal/config"
	"piped/internal/store"
	"piped/web"
)

type releaseBuildOverride struct {
	path   string
	before string
	after  string
}

func buildReleaseFixture(t *testing.T, version string, overrides ...releaseBuildOverride) string {
	t.Helper()
	directory := privateDirectory(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// Build from public source inputs and the test binary's immutable embedded
	// assets. A concurrent Vite build may replace web/dist in the live checkout.
	for _, input := range []string{"go.mod", "go.sum", "cmd", "internal", "pluginapi", "web/embed.go"} {
		copyBuildInput(t, root, directory, input)
	}
	for _, override := range overrides {
		path := filepath.Join(directory, override.path)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(data), override.before) != 1 {
			t.Fatal("fixture override no longer identifies exactly one source location", override.path)
		}
		if err := os.WriteFile(path, []byte(strings.Replace(string(data), override.before, override.after, 1)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	assets, err := web.Assets()
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.WalkDir(assets, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		target := filepath.Join(directory, "web", "dist", path)
		if entry.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		data, err := fs.ReadFile(assets, path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0600)
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	binary := filepath.Join(directory, "piped")
	command := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-trimpath", "-ldflags", "-X piped/internal/update.Version="+version, "-o", binary, "./cmd/piped")
	command.Dir = directory
	command.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build release fixture: %v: %s", err, output)
	}
	if err := os.Chmod(binary, 0755); err != nil {
		t.Fatal(err)
	}
	return binary
}

func copyBuildInput(t *testing.T, root, destination, name string) {
	t.Helper()
	err := filepath.WalkDir(filepath.Join(root, name), func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("build fixture input is not a regular file: %s", relative)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func initializedDataFixture(t *testing.T, listen, origin string) (string, []byte, string) {
	t.Helper()
	directory := privateDirectory(t)
	envFile := filepath.Join(directory, ".env")
	if err := config.GenerateEnv(envFile); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), "PIPED_DATA_DIRECTORY=/var/lib/piped", "PIPED_DATA_DIRECTORY="+directory)
	text = strings.ReplaceAll(text, "PIPED_LISTEN=127.0.0.1:8080", "PIPED_LISTEN="+listen)
	text = strings.ReplaceAll(text, "PIPED_PUBLIC_URL=http://127.0.0.1:8080", "PIPED_PUBLIC_URL="+origin)
	if err := os.WriteFile(envFile, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(context.Background(), filepath.Join(directory, "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	a := auth.New(db)
	if _, err := a.InitAdmin(context.Background(), "update-fixture", "fixture-update-password"); err != nil {
		t.Fatal(err)
	}
	_, token, err := a.Login(context.Background(), "update-fixture", "fixture-update-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return directory, []byte(text), token
}

func TestNativeUpdateRestartsRealServerAndPreservesSessionAndKey(t *testing.T) {
	old := buildReleaseFixture(t, "v1.0.0-update-test.1")
	updated := buildReleaseFixture(t, "v1.0.0-update-test.2")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := listener.Addr().String()
	listener.Close()
	directory, originalEnv, token := initializedDataFixture(t, listen, "http://"+listen)
	originalEnv, oldPlugins, newPlugins := installOfficialFixture(t, directory, directory, originalEnv)
	n := &nativeDeployment{binary: old, staged: old + ".next", previous: old + ".previous", pending: old + ".update-pending", env: append(os.Environ(), "PIPED_UPDATE_CHILD=1", "PIPED_ENV_FILE="+filepath.Join(directory, ".env")), health: "http://" + listen + "/api/ready", host: listen, client: healthClient()}
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	data, err := os.ReadFile(updated)
	if err != nil {
		t.Fatal(err)
	}
	n.download = fixtureHTTP(t, func(r *http.Request) (int, string) {
		if strings.HasSuffix(r.URL.Path, "/SHA256SUMS") {
			return 200, fmt.Sprintf("%x  piped-%s\n", sha256.Sum256(data), runtime.GOARCH)
		}
		return 200, string(data)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Healthy(ctx, "v1.0.0-update-test.1"); err != nil {
		t.Fatal(err)
	}
	agent := newTestAgent(t, n)
	agent.directory = directory
	agent.download = officialHTTP(t, oldPlugins, newPlugins)
	agent.apply(ctx, Release{Version: "v1.0.0-update-test.2"})
	if status := agent.snapshot(); status.Phase != "complete" {
		t.Fatal("real server update failed", status)
	}
	request, err := http.NewRequestWithContext(ctx, "GET", "http://"+listen+"/api/auth/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(&http.Cookie{Name: "piped_session", Value: token})
	response, err := healthClient().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var account struct {
		User struct {
			Username string `json:"username"`
		} `json:"user"`
	}
	if err := json.NewDecoder(response.Body).Decode(&account); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 || account.User.Username != "update-fixture" {
		t.Fatal("update lost persisted account/session", response.StatusCode, account)
	}
	assertFixturePlugin(t, ctx, "http://"+listen, listen, "piped_session", token, "2.0.0")
	if err := n.Rollback(ctx); err != nil {
		t.Fatal("native plugin rollback failed", err)
	}
	assertFixturePlugin(t, ctx, "http://"+listen, listen, "piped_session", token, "1.0.0")
	retained, err := os.ReadFile(filepath.Join(directory, ".env"))
	if err != nil || !bytes.Equal(retained, originalEnv) {
		t.Fatal("update changed deployment configuration or encryption key", err)
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseBinaryStartsItsOwnSupervisorAndStopsItsServer(t *testing.T) {
	binary := buildReleaseFixture(t, "v9.0.0-update-test.1")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := listener.Addr().String()
	listener.Close()
	directory, _, _ := initializedDataFixture(t, listen, "http://"+listen)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary)
	command.Env = append(os.Environ(), "PIPED_ENV_FILE="+filepath.Join(directory, ".env"), "PIPED_CONTAINER=0", "PIPED_UPDATE_CHILD=0")
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	joined := false
	t.Cleanup(func() {
		if !joined {
			_ = command.Process.Kill()
			<-done
		}
	})
	if err := waitReady(ctx, func() bool { return Healthcheck(ctx, listen, "v9.0.0-update-test.1") == nil }); err != nil {
		t.Fatal("integrated server did not become ready", err)
	}
	info, err := os.Stat(socketPath(directory))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("release did not provide its private integrated updater", info, err)
	}
	if err := NewClient(directory, "development").Start(ctx, "v100.0.0"); err == nil {
		t.Fatal("integrated supervisor accepted an unadvertised release")
	}
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		joined = true
		if err != nil {
			t.Fatalf("integrated shutdown failed: %v: %s", err, output.String())
		}
	case <-ctx.Done():
		t.Fatal("integrated shutdown did not finish", ctx.Err())
	}
	if err := Healthcheck(context.Background(), listen, "v9.0.0-update-test.1"); err == nil {
		t.Fatal("supervisor left an orphan server running")
	}
	if _, err := os.Stat(socketPath(directory)); !os.IsNotExist(err) {
		t.Fatal("supervisor left its socket behind", err)
	}
}
