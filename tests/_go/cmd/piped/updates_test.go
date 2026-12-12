package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/httpserver"
	"piped/internal/update"
)

func TestVersionCommandDoesNotReadConfigurationOrOpenDatabase(t *testing.T) {
	t.Setenv("PIPED_ENV_FILE", filepath.Join(t.TempDir(), "missing", ".env"))
	var output bytes.Buffer
	if err := run([]string{"version"}, nil, &output); err != nil {
		t.Fatal(err)
	}
	var metadata update.Metadata
	if err := json.Unmarshal(output.Bytes(), &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.Version != "development" || len(metadata.Schema) != 64 {
		t.Fatal(metadata)
	}
	startup := defaultStartup()
	failure := errors.New("schema metadata unavailable")
	startup.schema = func() (string, error) { return "", failure }
	if err := runWithStartup([]string{"version"}, nil, &output, startup); !errors.Is(err, failure) {
		t.Fatal("metadata failure ignored", err)
	}
}

func TestIntegratedSupervisorKeepsOriginalConfigurationAndArguments(t *testing.T) {
	if httpserver.DevelopmentBuild {
		return
	}
	for _, scenario := range []string{"supervisor", "executable"} {
		t.Run(scenario, func(t *testing.T) {
			address := startupConfiguration(t)
			original := update.Version
			update.Version = "v1.0.0"
			defer func() { update.Version = original }()
			t.Setenv("PIPED_UPDATE_CHILD", "")
			t.Setenv("PIPED_CONTAINER", "")
			failure := errors.New("supervisor boundary reached")
			startup := defaultStartup()
			called := false
			if scenario == "executable" {
				startup.executable = func() (string, error) { return "", failure }
			} else {
				startup.supervise = func(ctx context.Context, binary, directory, listen string, args []string) error {
					called = true
					if ctx.Err() != nil || binary == "" || directory != "/var/lib/piped" || listen != address || len(args) != 1 || args[0] != "serve" {
						t.Error("supervisor lost installation context", binary, directory, listen, args)
					}
					return failure
				}
			}
			if err := runWithStartup([]string{"serve"}, nil, &bytes.Buffer{}, startup); !errors.Is(err, failure) {
				t.Fatal("supervisor error lost", err)
			}
			if scenario == "supervisor" && !called {
				t.Fatal("release build did not supervise server")
			}
		})
	}
}

func TestIntegratedDockerModeAndScratchHealthCommand(t *testing.T) {
	options, err := parseOptions([]string{"updater", "--container", "piped-test", "--directory", "/private/data", "--state-directory", "/private/updater", "--docker-socket", "/private/docker.sock"}, &bytes.Buffer{})
	if err != nil || options.updateContainer != "piped-test" || options.updateDirectory != "/private/data" || options.updateStateDirectory != "/private/updater" || options.dockerSocket != "/private/docker.sock" {
		t.Fatal(options, err)
	}
	if err := run([]string{"updater", "--container", "../../unrelated"}, nil, &bytes.Buffer{}); err == nil {
		t.Fatal("updater accepted arbitrary container path")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ready" {
			t.Errorf("wrong readiness path %s", r.URL)
		}
		if err := json.NewEncoder(w).Encode(map[string]string{"version": "development"}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	listen := strings.TrimPrefix(server.URL, "http://")
	path := configurationFixture(t, "PIPED_LISTEN="+listen+"\n")
	t.Setenv("PIPED_ENV_FILE", path)
	if err := run([]string{"healthcheck"}, nil, &bytes.Buffer{}); err != nil {
		t.Fatal("scratch health command failed", err)
	}
}

func TestUpdaterRejectsInvalidCapacityConfigurationBeforeDockerAccess(t *testing.T) {
	t.Setenv("PIPED_ENV_FILE", configurationFixture(t, "PIPED_MIN_FREE_DISK_MIB=-1\n"))
	if err := run([]string{"updater", "--container", "owned-fixture"}, nil, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "PIPED_MIN_FREE_DISK_MIB") {
		t.Fatal("updater ignored invalid capacity configuration", err)
	}
}
