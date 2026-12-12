package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/config"
	"piped/internal/httpserver"
	"piped/internal/recovery"
	"piped/internal/store"
	"piped/internal/update"
)

func checkpointCLIInstallation(t *testing.T) (string, string) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := configurationFixture(t, "PIPED_DATA_DIRECTORY="+directory+"\n")
	t.Setenv("PIPED_ENV_FILE", path)
	db, err := store.Open(context.Background(), filepath.Join(directory, "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InitAdmin(context.Background(), "checkpoint-cli-admin", "synthetic hash"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	schema, err := store.SchemaFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	original := update.Version
	update.Version = "v1.0.0-beta7"
	t.Cleanup(func() { update.Version = original })
	return path, schema
}

func TestHealthcheckRefusesUnreadablePrivateUpgradeStateWithoutOutput(t *testing.T) {
	envFile, _ := checkpointCLIInstallation(t)
	settings, err := config.LoadConfiguration(envFile)
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(settings.DataDirectory, ".piped-upgrade")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "current"), []byte("damaged encrypted journal"), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := run([]string{"healthcheck"}, nil, &output); err == nil || output.Len() != 0 {
		t.Fatal("healthcheck acknowledged damaged private state or printed recovery details", err, output.String())
	}
}

func TestPrivateCheckpointCommandPreparesRestoresAndCommitsExactVersion(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(map[bool]string{false: "commit candidate", true: "restore previous"}[rollback], func(t *testing.T) {
			_, schema := checkpointCLIInstallation(t)
			var output bytes.Buffer
			if err := run([]string{"update-checkpoint", "--action", "prepare", "--target-version", "v1.0.0", "--target-schema", schema}, nil, &output); err != nil {
				t.Fatal(err)
			}
			if err := run([]string{"update-checkpoint", "--action", "status"}, nil, &output); err != nil {
				t.Fatal(err)
			}
			var status recovery.UpgradeStatus
			if err := json.Unmarshal(output.Bytes(), &status); err != nil || status.Phase != "ready" || status.Source != "v1.0.0-beta7" || status.Target != "v1.0.0" || status.TargetSchema != schema {
				t.Fatal("maintenance status lost the verified release identity", err)
			}
			for _, secret := range []string{"authority", "passphrase", "PIPED_ENCRYPTION_KEY", "synthetic hash"} {
				if bytes.Contains(output.Bytes(), []byte(secret)) {
					t.Fatal("maintenance status exposed a private capability")
				}
			}
			if err := run([]string{"update-checkpoint", "--action", "commit"}, nil, &bytes.Buffer{}); err == nil {
				t.Fatal("previous binary committed the candidate's checkpoint")
			}
			update.Version = "v1.0.0"
			if rollback {
				if err := run([]string{"update-checkpoint", "--action", "rollback-intent"}, nil, &bytes.Buffer{}); err != nil {
					t.Fatal(err)
				}
				if err := run([]string{"update-checkpoint", "--action", "commit"}, nil, &bytes.Buffer{}); err == nil {
					t.Fatal("candidate committed after the coordinator decided to roll back")
				}
				if err := run([]string{"update-checkpoint", "--action", "restore"}, nil, &bytes.Buffer{}); err != nil {
					t.Fatal(err)
				}
				update.Version = "v1.0.0-beta7"
			}
			if err := run([]string{"update-checkpoint", "--action", "commit"}, nil, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			if !rollback {
				if err := run([]string{"update-checkpoint", "--action", "restore"}, nil, &bytes.Buffer{}); !errors.Is(err, recovery.ErrUpgradeCommitted) {
					t.Fatal("maintenance command could roll back an acknowledged upgrade", err)
				}
			}
		})
	}
}

func TestPrivateCheckpointPreflightDoesNotCreateRecoveryState(t *testing.T) {
	envFile, _ := checkpointCLIInstallation(t)
	settings, err := config.LoadConfiguration(envFile)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := run([]string{"update-checkpoint", "--action", "preflight"}, nil, &output); err != nil || output.Len() != 0 {
		t.Fatal("read-only preflight failed or printed private data", err, output.String())
	}
	if _, err := os.Stat(filepath.Join(settings.DataDirectory, ".piped-upgrade")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preflight created recovery authority", err)
	}
	if err := run([]string{"update-checkpoint", "--action", "preflight", "--target-version", "v1.0.0"}, nil, &output); err == nil {
		t.Fatal("preflight accepted candidate mutation arguments")
	}
}

func TestCheckpointStatusRefusesPublicConfigurationWithoutOutput(t *testing.T) {
	envFile, _ := checkpointCLIInstallation(t)
	if err := os.Chmod(envFile, 0644); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := run([]string{"update-checkpoint", "--action", "status"}, nil, &output); err == nil || output.Len() != 0 {
		t.Fatal("checkpoint status accepted unsafe configuration or exposed partial output", err)
	}
}

func TestCheckpointStartupAndHTTPGateKeepOriginAndHeaderDefenses(t *testing.T) {
	envFile, schema := checkpointCLIInstallation(t)
	if err := run([]string{"update-checkpoint", "--action", "prepare", "--target-version", "v1.0.0", "--target-schema", schema}, nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_UPDATE_CHILD", "1")
	t.Setenv("PIPED_CONTAINER", "1")
	startup := defaultStartup()
	startup.database = func(context.Context, store.Config) (*store.Store, error) {
		t.Fatal("wrong binary reached migration before its checkpoint identity was verified")
		return nil, errors.New("unreachable")
	}
	if err := runWithStartup([]string{"serve"}, nil, &bytes.Buffer{}, startup); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatal("wrong binary entered candidate startup", err)
	}
	_, gate, err := recovery.UpgradeStartup(context.Background(), envFile, "v1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := httpserver.New(nil, httpserver.Config{Listen: "127.0.0.1:8080", Origin: "http://127.0.0.1:8080", UpgradeGate: gate})
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"same origin", "cross origin", "untrusted host"} {
		for _, route := range []struct {
			method, path      string
			crossOriginStatus int
		}{
			{http.MethodPost, "/api/v1/hosts", http.StatusForbidden},
			{http.MethodPost, "/api/hosts", http.StatusForbidden},
			{http.MethodPost, "/api/development/v1/hosts", http.StatusForbidden},
			{http.MethodGet, "/api/runs/id/hosts/host/terminal", http.StatusServiceUnavailable},
			{http.MethodPost, "/mcp", http.StatusServiceUnavailable},
			{http.MethodGet, "/mcp/", http.StatusServiceUnavailable},
		} {
			request := httptest.NewRequest(route.method, "http://127.0.0.1:8080"+route.path, strings.NewReader(`{}`))
			request.Header.Set("X-Piped-Request", "1")
			request.Header.Set("Origin", "http://127.0.0.1:8080")
			expected := http.StatusServiceUnavailable
			if scenario == "cross origin" {
				request.Header.Set("Origin", "https://untrusted.example")
				expected = route.crossOriginStatus
			} else if scenario == "untrusted host" {
				request.Host = "untrusted.example"
				expected = http.StatusForbidden
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != expected || response.Header().Get("Content-Security-Policy") == "" || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("checkpoint gate weakened the existing HTTP boundary", scenario, route, response.Code, response.Header())
			}
			if scenario == "same origin" && response.Header().Get("Retry-After") == "" {
				t.Fatal("waiting clients were not told to retry")
			}
		}
	}
}

func TestCheckpointCommandRejectsInvalidArgumentsWithoutMutatingDatabase(t *testing.T) {
	envFile, _ := checkpointCLIInstallation(t)
	for _, arguments := range [][]string{{"update-checkpoint"}, {"update-checkpoint", "--action", "unknown"}, {"update-checkpoint", "--action", "restore", "--target-version", "v1.0.0"}, {"update-checkpoint", "--action", "commit", "--target-schema", strings.Repeat("a", 64)}} {
		if err := run(arguments, nil, &bytes.Buffer{}); err == nil {
			t.Fatal("invalid maintenance command accepted", arguments)
		}
	}
	if err := run([]string{"update-checkpoint", "--action", "status"}, nil, &bytes.Buffer{}); err != nil {
		t.Fatal("ordinary installation status failed", err)
	}
	settings, err := config.LoadConfiguration(envFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(settings.DataDirectory, ".piped-upgrade")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid maintenance operation created recovery state", err)
	}
}

func TestHealthcheckCanUsePublicReadinessWithoutThePrivateDeploymentKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ready" || r.Header.Get("X-Piped-Upgrade-Probe") != "" {
			t.Error("keyless healthcheck did not use ordinary public readiness")
		}
		if err := json.NewEncoder(w).Encode(update.Metadata{Version: update.Version}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), ".env")
	settings := "PIPED_LISTEN=" + strings.TrimPrefix(server.URL, "http://") + "\nPIPED_DATA_DIRECTORY=" + t.TempDir() + "\n"
	if err := os.WriteFile(path, []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_ENV_FILE", path)
	if err := run([]string{"healthcheck"}, nil, &bytes.Buffer{}); err != nil {
		t.Fatal("ordinary readiness acquired a new deployment-key requirement", err)
	}
}
