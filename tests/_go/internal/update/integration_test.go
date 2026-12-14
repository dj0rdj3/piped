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
	"strconv"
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

// Updates require a fixed published port so rollback retains the UI address.
func loopbackFixturePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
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
		if override.before == "" {
			file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.WriteString(override.after); err != nil {
				file.Close()
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			continue
		}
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

// Each fixture release adds immutable migrations and a real recoverable table.
// Earlier definitions are unchanged, so the real migration checksum validation
// and historical schema restoration remain part of every process-level test.
func schemaReleaseOverrides(t *testing.T, additions int) []releaseBuildOverride {
	t.Helper()
	latest := map[string]int{}
	for _, family := range []string{"sqlite", "postgres", "mysql"} {
		entries, err := os.ReadDir(filepath.Join("..", "store", "migrations", family))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
				continue
			}
			version, err := strconv.Atoi(strings.SplitN(entry.Name(), "_", 2)[0])
			if err != nil {
				t.Fatal(err)
			}
			if version > latest[family] {
				latest[family] = version
			}
		}
	}
	var overrides []releaseBuildOverride
	var tables strings.Builder
	for index := 1; index <= additions; index++ {
		name := fmt.Sprintf("release_fixture_%d", index)
		tables.WriteString(fmt.Sprintf("\n\t{%q, \"id,value\"},", name))
		for _, family := range []string{"sqlite", "postgres", "mysql"} {
			number := latest[family] + index
			overrides = append(overrides, releaseBuildOverride{path: fmt.Sprintf("internal/store/migrations/%s/%03d_fixture_%d.sql", family, number, index), after: "CREATE TABLE " + name + " (id VARCHAR(100) PRIMARY KEY, value TEXT NOT NULL);\n"})
		}
	}
	if additions > 0 {
		overrides = append(overrides, releaseBuildOverride{path: "internal/store/snapshot.go", before: "var snapshotTables = []snapshotTable{", after: "var snapshotTables = []snapshotTable{" + tables.String()})
	}
	return overrides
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

func fixtureMigrationVersion(t *testing.T, directory string) int {
	t.Helper()
	version, err := store.InspectDatabaseVersion(context.Background(), store.Config{Path: filepath.Join(directory, "piped.db")})
	if err != nil || len(version.Migrations) == 0 {
		t.Fatal("fixture has no initialized migration history", err)
	}
	return version.Migrations[len(version.Migrations)-1].Version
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
	oldBytes, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	registerAssetFixtures(t, agent.download, func(version string) map[string][]byte {
		binary, plugins := data, newPlugins
		if version == "v1.0.0-update-test.1" {
			binary, plugins = oldBytes, oldPlugins
		}
		return map[string][]byte{"piped-" + runtime.GOARCH: binary, "piped-plugins.tar.gz": plugins}
	})
	metadata, err := n.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	signAgentFixturesWithSchema(t, agent, metadata.Schema, "v1.0.0-update-test.1", "v1.0.0-update-test.2")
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
