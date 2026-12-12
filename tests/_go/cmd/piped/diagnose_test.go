package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/capacity"
	"piped/internal/config"
	"piped/internal/store"
	"piped/internal/update"
)

func TestDiagnosticCodesDoNotRevealConfigurationOrUnderlyingFailures(t *testing.T) {
	for _, scenario := range []string{"healthy", "configuration", "storage-low", "storage-unknown", "database", "pending", "server", "disabled"} {
		t.Run(scenario, func(t *testing.T) {
			settings := &config.Configuration{DatabaseDriver: "postgres", DatabaseDSN: "postgres://private-user:private-password@private-host/db", DataDirectory: "/private-directory", PluginDataDirectory: "/private-plugins", MinimumFreeDiskMiB: 256}
			if scenario == "disabled" {
				settings.MinimumFreeDiskMiB = 0
			}
			calls := 0
			dependencies := diagnosticDependencies{
				configuration: func(string) (*config.Configuration, error) {
					if scenario == "configuration" {
						return nil, errors.New("private configuration details")
					}
					return settings, nil
				},
				database: func(_ context.Context, selected store.Config) (store.DatabaseVersion, error) {
					calls++
					if selected.DSN != settings.DatabaseDSN {
						t.Fatal("diagnostic selected another database")
					}
					if scenario == "database" {
						return store.DatabaseVersion{}, errors.New(settings.DatabaseDSN)
					}
					if scenario == "pending" {
						return store.DatabaseVersion{Pending: 1}, nil
					}
					return store.DatabaseVersion{}, nil
				},
				storage: func(ctx context.Context, minimum uint32, paths ...string) capacity.State {
					calls++
					if _, bounded := ctx.Deadline(); !bounded {
						t.Fatal("capacity probe has no deadline")
					}
					if len(paths) != 2 || paths[0] != settings.DataDirectory || paths[1] != settings.PluginDataDirectory {
						t.Fatal("capacity probe omitted configured storage")
					}
					available := uint64(1024)
					if scenario == "storage-low" {
						available = 128
					}
					return capacity.State{Known: scenario != "storage-unknown", Limited: scenario == "storage-low" || scenario == "storage-unknown", MinimumMiB: minimum, AvailableMiB: available}
				},
				ready: func(context.Context, string, string) error {
					calls++
					if scenario == "server" {
						return errors.New("private server address")
					}
					return nil
				},
			}
			var output bytes.Buffer
			err := runDiagnostics(context.Background(), "/private-settings", &output, dependencies)
			wantOK := scenario == "healthy" || scenario == "disabled"
			if (err == nil) != wantOK {
				t.Fatal("incorrect diagnostic exit status", err)
			}
			if strings.Contains(output.String(), "private") || err != nil && strings.Contains(err.Error(), "private") {
				t.Fatal("private diagnostic details escaped", output.String(), err)
			}
			var report diagnosticReport
			if err := json.Unmarshal(output.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if scenario == "configuration" {
				if calls != 0 || report.Configuration.Code != "configuration_invalid" || report.Database.Code != "not_checked" {
					t.Fatal("invalid configuration triggered further inspection", report)
				}
				return
			}
			if calls != 3 {
				t.Fatal("diagnostic silently omitted a check", calls)
			}
			expected := map[string]string{"healthy": "ok", "disabled": "capacity_check_disabled", "storage-low": "storage_low", "storage-unknown": "storage_unavailable", "database": "database_unavailable", "pending": "migrations_pending", "server": "server_not_ready_or_version_mismatch"}[scenario]
			codes := []string{report.Storage.Code, report.Database.Code, report.Server.Code}
			if !strings.Contains(strings.Join(codes, ","), expected) {
				t.Fatal("actionable failure code missing", report)
			}
			if scenario == "disabled" && report.AvailableFreeMiB != nil {
				t.Fatal("disabled probe invented a capacity measurement")
			}
		})
	}
}

type diagnosticFailedWriter struct{}

func (diagnosticFailedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestDiagnosticCommandIsReadOnlyAndUsesTheSelectedInstallation(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(directory, "piped.db")
	db, err := store.Open(context.Background(), file)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/ready" {
			t.Error("diagnostics made an unrelated HTTP request", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"version": update.Version})
	}))
	defer server.Close()
	path := configurationFixture(t, "PIPED_DATA_DIRECTORY="+directory+"\nPIPED_DATABASE_PATH="+file+"\nPIPED_LISTEN="+strings.TrimPrefix(server.URL, "http://")+"\nPIPED_MIN_FREE_DISK_MIB=0\n")
	t.Setenv("PIPED_ENV_FILE", path)
	var output bytes.Buffer
	if err := run([]string{"diagnose"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err, output.String())
	}
	var report diagnosticReport
	if err := json.Unmarshal(output.Bytes(), &report); err != nil || !report.Database.OK || !report.Server.OK || report.DatabaseDriver != "sqlite" {
		t.Fatal("healthy installation diagnosis failed", report, err)
	}
	after, err := os.ReadFile(file)
	if err != nil || sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatal("diagnostics modified the database", err)
	}
	if err := diagnose(context.Background(), path, diagnosticFailedWriter{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("diagnostic output error was hidden", err)
	}
	missing := filepath.Join(directory, "not-initialized.db")
	t.Setenv("PIPED_DATABASE_PATH", missing)
	output.Reset()
	if err := run([]string{"diagnose"}, strings.NewReader(""), &output); err == nil {
		t.Fatal("missing database reported healthy")
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("diagnostics initialized a missing database", err)
	}
	if strings.Contains(output.String(), missing) {
		t.Fatal("diagnostics exposed the database path")
	}
}
