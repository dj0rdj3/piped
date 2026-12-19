package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestNativeUIUpdatesRefreshBothProcessesTwiceAndRollbackFailedSupervisor(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("native release supervision requires Linux")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	versions := []string{"v1.0.0-update-test.1", "v1.0.0-update-test.2", "v1.0.0-update-test.3", "v1.0.0-update-test.4", "v1.0.0-update-test.5"}
	trustOverride, signers := fixtureTrustOverride(t, versions)
	assets := map[string][]byte{}
	var latest atomic.Value
	latest.Store(versions[2])
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/releases" {
			if err := json.NewEncoder(w).Encode([]map[string]any{{"tag_name": latest.Load(), "prerelease": true, "draft": false}}); err != nil {
				t.Error(err)
			}
			return
		}
		data, exists := assets[request.URL.Path]
		if !exists {
			t.Errorf("unexpected isolated release request: %s", request.URL.Path)
			http.NotFound(w, request)
			return
		}
		if _, err := w.Write(data); err != nil {
			t.Error(err)
		}
	}))
	defer fixture.Close()
	// Only the fixture's public release locations and cache wait are changed.
	// The installed executable, UI/session/origin checks, checksums, private
	// journals, OS exec and both real server startups remain the production code.
	overrides := []releaseBuildOverride{
		trustOverride,
		{path: "internal/update/provenance.go", before: `base := repository + "/releases/download/" + version + "/"`, after: `base := "` + fixture.URL + `/assets/" + version + "/"`},
		{path: "internal/update/release.go", before: "https://api.github.com/repos/dj0rdj3/piped/releases?per_page=100", after: fixture.URL + "/releases"},
		{path: "internal/update/release.go", before: `base := repository + "/releases/download/" + version + "/"`, after: `base := "` + fixture.URL + `/assets/" + version + "/"`},
		{path: "internal/update/release.go", before: "time.Since(c.checked) < time.Hour", after: "time.Since(c.checked) < time.Second"},
	}
	var firstBinary string
	schemas := make([]string, len(versions))
	for index, version := range versions {
		selected := append([]releaseBuildOverride{}, overrides...)
		selected = append(selected, schemaReleaseOverrides(t, index)...)
		if index == 4 {
			selected = append(selected, releaseBuildOverride{path: "cmd/piped/main.go",
				before: "if options.command == \"serve\" {\n\t\tif err := recovery.Resume",
				after:  "if options.command == \"serve\" {\n\t\tif os.Getenv(\"PIPED_UPDATE_CHILD\") == \"1\" {\n\t\t\tif executable, err := os.Executable(); err == nil {\n\t\t\t\tif _, err := os.Stat(executable + \".update-handoff\"); err == nil { return errors.New(\"fixture second-start failure\") }\n\t\t\t}\n\t\t}\n\t\tif err := recovery.Resume"})
		}
		binary := buildReleaseFixture(t, version, selected...)
		data, err := os.ReadFile(binary)
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			firstBinary = binary
		}
		bundle := officialBundle(t, map[string][]byte{"fixture": officialArchive(t, "fixture", fmt.Sprintf("%d.0.0", index+1))})
		base := "/assets/" + version + "/"
		assets[base+"piped-"+runtime.GOARCH] = data
		assets[base+"piped-plugins.tar.gz"] = bundle
		assets[base+"SHA256SUMS"] = []byte(fmt.Sprintf("%x  piped-%s\n%x  piped-plugins.tar.gz\n", sha256.Sum256(data), runtime.GOARCH, sha256.Sum256(bundle)))
		metadata, err := binaryMetadata(ctx, binary)
		if err != nil {
			t.Fatal(err)
		}
		schemas[index] = metadata.Schema
		manifest, proof := fixtureReleaseManifest(t, signers[version], version, metadata.Schema, composeNewDigest, map[string][]byte{"piped-" + runtime.GOARCH: data, "piped-plugins.tar.gz": bundle})
		assets[base+"release-manifest.json"] = manifest
		assets[base+"release-manifest.sigstore.json"] = proof
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := listener.Addr().String()
	listener.Close()
	directory, configuration, token := initializedDataFixture(t, listen, "http://"+listen)
	initialMigration := fixtureMigrationVersion(t, directory)
	configuration, _, _ = installOfficialFixture(t, directory, directory, configuration)
	// Reproduce a service restart after the installed path was replaced but
	// before the old supervisor published its later handoff. The candidate
	// process must reload restored code before the first browser update.
	processEnvironment := append(os.Environ(), "PIPED_ENV_FILE="+filepath.Join(directory, ".env"), "PIPED_CONTAINER=0", "PIPED_UPDATE_CHILD=0")
	interrupted := &nativeDeployment{binary: firstBinary, previous: firstBinary + ".previous", staged: firstBinary + ".next", pending: firstBinary + ".update-pending", env: processEnvironment}
	base := "/assets/" + versions[1] + "/"
	interrupted.download = fixtureHTTP(t, func(request *http.Request) (int, string) {
		return http.StatusOK, string(assets[base+filepath.Base(request.URL.Path)])
	})
	registerAssetFixtures(t, interrupted.download, func(string) map[string][]byte {
		return map[string][]byte{"piped-" + runtime.GOARCH: assets[base+"piped-"+runtime.GOARCH]}
	})
	before, err := interrupted.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := signers[versions[1]].authority.verifyManifest(assets[base+"release-manifest.json"], assets[base+"release-manifest.sigstore.json"], versions[1])
	if err != nil {
		t.Fatal(err)
	}
	prepared := context.WithValue(ctx, releaseProofContext{}, map[string]*releaseManifest{versions[1]: verified})
	if err := interrupted.Prepare(prepared, Release{Version: versions[1]}, before); err != nil {
		t.Fatal(err)
	}
	if err := interrupted.Backup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := interrupted.Replace(ctx); err != nil {
		t.Fatal(err)
	}
	commandPath := filepath.Join(t.TempDir(), "piped")
	if err := os.Symlink(firstBinary, commandPath); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, commandPath)
	command.Env = processEnvironment
	var logs bytes.Buffer
	command.Stdout, command.Stderr = &logs, &logs
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	joined := false
	t.Cleanup(func() {
		if !joined {
			_ = command.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(50 * time.Second):
				_ = command.Process.Kill()
				<-done
			}
		}
	})
	client := healthClient()
	request := func(method, path, body string) (int, []byte) {
		call, err := http.NewRequestWithContext(ctx, method, "http://"+listen+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		call.Header.Set("Origin", "http://"+listen)
		call.Header.Set("X-Piped-Request", "1")
		call.Header.Set("Content-Type", "application/json")
		call.AddCookie(&http.Cookie{Name: "piped_session", Value: token})
		response, err := client.Do(call)
		if err != nil {
			return 0, nil
		}
		defer response.Body.Close()
		data, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		if err != nil {
			return 0, nil
		}
		return response.StatusCode, data
	}
	if err := waitReady(ctx, func() bool {
		updater := NewClient(directory, versions[0])
		ready, err := get(ctx, updater.client, "http://updater/ready", 4096)
		return err == nil && bytes.Contains(ready, []byte(versions[0])) && Healthcheck(ctx, listen, versions[0]) == nil
	}); err != nil {
		t.Fatalf("interrupted update did not reload both restored processes: %v; logs: %s", err, logs.String())
	}
	if err := os.Chmod(firstBinary, 0775); err != nil {
		t.Fatal(err)
	}
	status, data := request(http.MethodGet, "/api/update", "")
	var blocked Status
	if status != http.StatusOK || json.Unmarshal(data, &blocked) != nil || blocked.Managed || blocked.Current != versions[0] || blocked.Available.Version != versions[2] || !strings.Contains(blocked.Message, "executable permissions") {
		t.Fatalf("authenticated UI lost the permission diagnosis or release notice: %d %s", status, data)
	}
	status, data = request(http.MethodPost, "/api/update", `{"version":"`+versions[2]+`"}`)
	if status == http.StatusAccepted {
		t.Fatalf("authenticated update bypassed the permission block: %d %s", status, data)
	}
	if err := os.Chmod(firstBinary, 0755); err != nil {
		t.Fatal(err)
	}
	for round, selected := range versions[2:] {
		latest.Store(selected)
		if err := waitReady(ctx, func() bool {
			status, data := request(http.MethodGet, "/api/update", "")
			var result Status
			return status == 200 && json.Unmarshal(data, &result) == nil && result.Available.Version == selected
		}); err != nil {
			t.Fatal("release was not advertised through the authenticated UI", err)
		}
		status, data := request(http.MethodPost, "/api/update", `{"version":"`+selected+`"}`)
		if status != http.StatusAccepted {
			t.Fatalf("UI update refused: %d %s", status, data)
		}
		expected, phase, pluginVersion := selected, "complete", fmt.Sprintf("%d.0.0", round+3)
		if round == 2 {
			expected, phase, pluginVersion = versions[3], "rolled_back", "4.0.0"
		}
		if err := waitReady(ctx, func() bool {
			status, data := request(http.MethodGet, "/api/update", "")
			var result Status
			return status == 200 && json.Unmarshal(data, &result) == nil && result.Current == expected && result.Phase == phase
		}); err != nil {
			t.Fatalf("whole native update did not finish: %v; logs: %s", err, logs.String())
		}
		if err := Healthcheck(ctx, listen, expected); err != nil {
			t.Fatal(err)
		}
		if target, err := os.Readlink(commandPath); err != nil || target != firstBinary {
			t.Fatal("native replacement changed the command symlink", target, err)
		}
		output, err := exec.CommandContext(ctx, commandPath, "version").Output()
		var metadata Metadata
		if err != nil || json.Unmarshal(output, &metadata) != nil || metadata.Version != expected {
			t.Fatal("command symlink did not invoke the installed release", string(output), err)
		}
		updater := NewClient(directory, expected)
		ready, err := get(ctx, updater.client, "http://updater/ready", 4096)
		if err != nil || !bytes.Contains(ready, []byte(expected)) {
			t.Fatal("native updater retained old code", string(ready), err)
		}
		running, err := os.Stat("/proc/" + strconv.Itoa(command.Process.Pid) + "/exe")
		if err != nil {
			t.Fatal(err)
		}
		installed, err := os.Stat(firstBinary)
		if err != nil || !os.SameFile(running, installed) {
			t.Fatal("supervisor PID still executes the old inode", err)
		}
		if status, _ := request(http.MethodGet, "/api/auth/me", ""); status != 200 {
			t.Fatal("update revoked the existing browser session", status)
		}
		stored, err := os.ReadFile(filepath.Join(directory, ".env"))
		if err != nil || !bytes.Equal(stored, configuration) {
			t.Fatal("update changed configuration or deployment key", err)
		}
		assertFixturePlugin(t, ctx, "http://"+listen, listen, "piped_session", token, pluginVersion)
		inspection := exec.CommandContext(ctx, firstBinary, "database-version")
		inspection.Env = processEnvironment
		report, err := inspection.CombinedOutput()
		var database struct {
			Schema     string `json:"schema"`
			Pending    int    `json:"pending_migrations"`
			Migrations []struct {
				Version int `json:"version"`
			} `json:"migrations"`
		}
		expectedIndex := round + 2
		if round == 2 {
			expectedIndex = 3
		}
		if err != nil || json.Unmarshal(report, &database) != nil || database.Schema != schemas[expectedIndex] || database.Pending != 0 || len(database.Migrations) == 0 || database.Migrations[len(database.Migrations)-1].Version != initialMigration+expectedIndex {
			t.Fatalf("native update did not preserve the exact expected schema: %v: %s", err, report)
		}
		for _, path := range []string{firstBinary + ".update-pending", firstBinary + ".update-handoff"} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("completed handoff retained pending state", path, err)
			}
		}
	}
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		joined = true
		if err != nil {
			t.Fatalf("updated supervisor could not stop cleanly: %v: %s", err, logs.String())
		}
	case <-ctx.Done():
		t.Fatal("native supervisor did not stop", ctx.Err())
	}
}
