package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"piped/internal/recovery"
)

func executableFixture(t *testing.T, path, version, schema string) []byte {
	t.Helper()
	metadata, err := json.Marshal(Metadata{Version: version, Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("#!/bin/sh\nif [ \"$1\" = version ]; then\nprintf '%s\\n' '" + string(metadata) + "'\nexit 0\nfi\ntrap 'exit 0' TERM\nwhile :; do sleep 0.02; done\n")
	if err := os.WriteFile(path, data, 0700); err != nil {
		t.Fatal(err)
	}
	return data
}

func nativeFixture(t *testing.T) *nativeDeployment {
	t.Helper()
	directory := privateDirectory(t)
	path := filepath.Join(directory, "piped")
	executableFixture(t, path, "v1.0.0", strings.Repeat("a", 64))
	n := &nativeDeployment{binary: path, previous: path + ".previous", staged: path + ".next", pending: path + ".update-pending", supervisorVersion: "v1.0.0", env: []string{"PATH=/usr/bin:/bin", "PIPED_UPDATE_CHILD=1"}}
	// This executable models file/process replacement, while the real-process
	// suites exercise the actual encrypted checkpoint and database operations.
	var checkpoint recovery.UpgradeStatus
	n.checkpointRunner = func(_ context.Context, _ string, arguments ...string) ([]byte, error) {
		if len(arguments) < 2 || arguments[0] != "--action" {
			return nil, errors.New("invalid fixture maintenance request")
		}
		switch arguments[1] {
		case "preflight":
			if len(arguments) != 2 {
				return nil, errors.New("preflight must be a read-only inspection without candidate arguments")
			}
			return nil, nil
		case "prepare":
			if len(arguments) != 6 || arguments[2] != "--target-version" || arguments[4] != "--target-schema" {
				return nil, errors.New("fixture maintenance lost verified candidate metadata")
			}
			checkpoint = recovery.UpgradeStatus{ID: strings.Repeat("d", 64), Phase: "ready", Source: "v1.0.0", SourceSchema: strings.Repeat("a", 64), Target: arguments[3], TargetSchema: arguments[5]}
		case "restore":
			checkpoint.Phase = "restored"
		case "rollback-intent":
			checkpoint.Phase = "rollback_pending"
		case "commit":
			if checkpoint.Phase == "restored" {
				checkpoint.Phase = "rolled_back"
			} else {
				checkpoint.Phase = "committed"
			}
		case "status":
			return json.Marshal(checkpoint)
		default:
			return nil, errors.New("unknown fixture maintenance request")
		}
		return nil, nil
	}
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	return n
}

func stageFixture(t *testing.T, n *nativeDeployment, version, schema string) {
	t.Helper()
	data := executableFixture(t, filepath.Join(t.TempDir(), "candidate"), version, schema)
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	n.download = fixtureHTTP(t, func(r *http.Request) (int, string) {
		if strings.HasSuffix(r.URL.Path, "/SHA256SUMS") {
			return 200, hash + "  piped-" + runtime.GOARCH + "\n"
		}
		return 200, string(data)
	})
	registerAssetFixtures(t, n.download, func(string) map[string][]byte { return map[string][]byte{"piped-" + runtime.GOARCH: data} })
}

func readyFixture(t *testing.T, n *nativeDeployment, version string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ready" || r.Host != n.host {
			t.Errorf("invalid health probe: %s %s", r.Host, r.URL)
		}
		if err := json.NewEncoder(w).Encode(map[string]string{"version": version}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	n.health = server.URL + "/api/ready"
	n.host = "127.0.0.1:8080"
	n.client = server.Client()
}

func TestNativeReplacementAndRecoveryPreserveOriginalBytes(t *testing.T) {
	n := nativeFixture(t)
	current, err := n.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(n.binary)
	if err != nil {
		t.Fatal(err)
	}
	stageFixture(t, n, "v1.0.1", strings.Repeat("a", 64))
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err == nil {
		t.Fatal("started duplicate child")
	}
	if err := n.Prepare(preparedFixtureContext(t, context.Background(), n, "v1.0.1"), Release{Version: "v1.0.1"}, current); err != nil {
		t.Fatal(err)
	}
	stillCurrent, err := os.ReadFile(n.binary)
	if err != nil || string(stillCurrent) != string(original) {
		t.Fatal("preparation replaced running executable", err)
	}
	if err := n.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := n.Replace(context.Background()); err != nil {
		t.Fatal(err)
	}
	metadata, err := n.Current(context.Background())
	if err != nil || metadata.Version != "v1.0.1" {
		t.Fatal(metadata, err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	readyFixture(t, n, "v1.0.0")
	if err := n.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	restored, err := os.ReadFile(n.binary)
	if err != nil || string(restored) != string(original) {
		t.Fatal("rollback did not restore exact original", err)
	}
	if _, err := os.Stat(n.pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("rollback left pending journal", err)
	}
}

func TestNativeCommitRequiresMatchingHealthyVersion(t *testing.T) {
	n := nativeFixture(t)
	stageFixture(t, n, "v1.0.1", strings.Repeat("a", 64))
	metadata, err := n.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Prepare(preparedFixtureContext(t, context.Background(), n, "v1.0.1"), Release{Version: "v1.0.1"}, metadata); err != nil {
		t.Fatal(err)
	}
	if err := n.Replace(context.Background()); err != nil {
		t.Fatal(err)
	}
	readyFixture(t, n, "v1.0.1")
	if err := n.Healthy(context.Background(), "v1.0.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(n.previous); err != nil {
		t.Fatal("successful update removed recovery executable", err)
	}
	if _, err := os.Stat(n.pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("successful update not committed", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := n.Healthy(ctx, "v9.0.0"); err == nil {
		t.Fatal("accepted wrong version or cancelled health check")
	}
}

func TestNativePreparationRejectsUnsafeOrIncompatibleCandidates(t *testing.T) {
	for _, scenario := range []string{"schema", "version", "invalid-metadata", "missing-binary", "writable-binary", "occupied-stage", "occupied-backup", "occupied-journal", "offline"} {
		t.Run(scenario, func(t *testing.T) {
			n := nativeFixture(t)
			original, err := os.ReadFile(n.binary)
			if err != nil {
				t.Fatal(err)
			}
			current := Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
			version, schema := "v1.0.1", current.Schema
			if scenario == "schema" {
				schema = strings.Repeat("b", 64)
			}
			if scenario == "version" {
				version = "v9.0.0"
			}
			if scenario == "invalid-metadata" {
				schema = "bad"
			}
			stageFixture(t, n, version, schema)
			switch scenario {
			case "missing-binary":
				if err := os.Remove(n.binary); err != nil {
					t.Fatal(err)
				}
			case "writable-binary":
				if err := os.Chmod(n.binary, 0777); err != nil {
					t.Fatal(err)
				}
			case "occupied-stage":
				if err := os.Symlink(n.binary, n.staged); err != nil {
					t.Fatal(err)
				}
			case "occupied-backup":
				if err := os.Mkdir(n.previous, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(n.previous, "keep"), []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			case "occupied-journal":
				if err := os.WriteFile(n.pending, []byte("existing journal"), 0600); err != nil {
					t.Fatal(err)
				}
			case "offline":
				n.download = fixtureHTTP(t, func(*http.Request) (int, string) { return 503, "offline" })
			}
			if err := n.Prepare(preparedFixtureContext(t, context.Background(), n, "v1.0.1"), Release{Version: "v1.0.1"}, current); err == nil {
				t.Fatal("unsafe preparation succeeded")
			}
			if scenario != "missing-binary" {
				retained, err := os.ReadFile(n.binary)
				if err != nil || !bytes.Equal(retained, original) {
					t.Fatal("failed preparation changed the installed executable", err)
				}
			}
		})
	}
}

func TestMetadataAndProcessFailuresAreVisible(t *testing.T) {
	ctx := context.Background()
	if _, err := binaryMetadata(ctx, filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing executable accepted")
	}
	for _, output := range []string{"bad JSON", `{"version":"bad","schema":"x"}`, `{"version":"v1.0.0","schema":"x"}`} {
		path := filepath.Join(t.TempDir(), "piped")
		if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s' '"+output+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := binaryMetadata(ctx, path); err == nil {
			t.Fatal("invalid metadata accepted")
		}
	}
	n := nativeFixture(t)
	n.binary += "-missing"
	if err := n.Start(ctx); err == nil {
		t.Fatal("missing child executable ignored")
	}
	if err := n.Replace(ctx); err == nil {
		t.Fatal("missing candidate ignored")
	}
	if err := n.restore(context.Background()); err == nil {
		t.Fatal("missing recovery executable ignored")
	}
	if err := syncDirectory(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing installation directory ignored")
	}
	if err := writeExclusive(filepath.Join(t.TempDir(), "missing", "stage"), nil, 0700); err == nil {
		t.Fatal("missing stage directory ignored")
	}
}

func TestListenerMappingAndScratchHealthcheck(t *testing.T) {
	for _, scenario := range []struct{ listen, host, port string }{{"0.0.0.0:8080", "127.0.0.1", "8080"}, {"[::]:8080", "::1", "8080"}, {"127.0.0.1:8080", "127.0.0.1", "8080"}} {
		host, port, err := netSplitListen(scenario.listen)
		if err != nil || host != scenario.host || port != scenario.port {
			t.Fatal(host, port, err)
		}
	}
	for _, listen := range []string{"bad", ":8080", "127.0.0.1:"} {
		if _, _, err := netSplitListen(listen); err == nil {
			t.Fatal("invalid listener accepted")
		}
	}
	if err := Healthcheck(context.Background(), "bad", "v1.0.0"); err == nil {
		t.Fatal("invalid health listener accepted")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]string{"version": "v1.0.0"}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	listen := strings.TrimPrefix(server.URL, "http://")
	if err := Healthcheck(context.Background(), listen, "v1.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := Healthcheck(context.Background(), listen, "v9.0.0"); err == nil {
		t.Fatal("health probe accepted different server version")
	}
	server.Close()
	if err := Healthcheck(context.Background(), listen, "v1.0.0"); err == nil {
		t.Fatal("health probe ignored offline server")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitReady(ctx, func() bool { return false }); err == nil {
		t.Fatal("health wait ignored cancellation")
	}
}

func TestSupervisorDetectsChildExitAndRecoversInterruptedReplacement(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "piped")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 7\n"), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := listener.Addr().String()
	listener.Close()
	if err := Supervise(ctx, path, directory, listen, nil); err == nil {
		t.Fatal("supervisor silently outlived failed server")
	}
	if err := Supervise(ctx, path+"missing", directory, listen, nil); err == nil {
		t.Fatal("missing executable accepted")
	}
	if err := Supervise(ctx, path, directory, "bad", nil); err == nil {
		t.Fatal("invalid listener accepted")
	}
	if err := Supervise(ctx, path, filepath.Join(path, "not-a-directory"), listen, nil); err == nil {
		t.Fatal("invalid data directory accepted")
	}
	createdDirectory := filepath.Join(directory, "new-data")
	if err := Supervise(ctx, path, createdDirectory, listen, nil); err == nil {
		t.Fatal("failed fixture server silently outlived supervisor")
	}
	info, err := os.Stat(createdDirectory)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("new data directory was not created privately", info, err)
	}
	n := nativeFixture(t)
	if err := os.Link(n.binary, n.previous); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(n.pending, []byte("interrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	agent := newTestAgent(t, n)
	stopped, stop := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer stop()
	if err := agent.runNative(stopped, directory, n); err != nil {
		t.Fatal(err)
	}
	if agent.snapshot().Phase != "rolled_back" {
		t.Fatal(agent.snapshot())
	}
	if _, err := os.Stat(n.pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recovery journal retained", err)
	}
}
