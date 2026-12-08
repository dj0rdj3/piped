package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"piped/internal/auth"
	"piped/internal/credentials"
	"piped/internal/execution"
	"piped/internal/hosts"
	"piped/internal/httpserver"
	"piped/internal/jobs"
	"piped/internal/notifications"
	"piped/internal/plugins"
	"piped/internal/secrets"
	"piped/internal/store"
)

func startupConfiguration(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(t.TempDir(), "private", "piped.db")
	path := configurationFixture(t, "PIPED_DATABASE_PATH="+database+"\nPIPED_LISTEN="+address+"\nPIPED_PUBLIC_URL=http://"+address+"\n")
	t.Chdir(filepath.Dir(path))
	t.Setenv("PIPED_ENV_FILE", path)
	return address
}

func TestStartupFailuresReturnCauseAndReleaseAcquiredResources(t *testing.T) {
	for _, stage := range []string{"database", "assets", "credentials", "hosts", "jobs", "notifications", "official plugins", "plugins", "executions", "handler"} {
		t.Run(stage, func(t *testing.T) {
			address := startupConfiguration(t)
			startup := defaultStartup()
			failure := errors.New("fixture dependency unavailable")
			open := startup.database
			var opened *store.Store
			startup.database = func(ctx context.Context, config store.Config) (*store.Store, error) {
				var err error
				opened, err = open(ctx, config)
				return opened, err
			}
			switch stage {
			case "database":
				startup.database = func(context.Context, store.Config) (*store.Store, error) { return nil, failure }
			case "assets":
				startup.assets = func() (fs.FS, error) { return nil, failure }
			case "credentials":
				startup.credentials = func(context.Context, credentials.Repository, *secrets.Vault) (*credentials.Service, error) {
					return nil, failure
				}
			case "hosts":
				startup.hosts = func(context.Context, hosts.Repository, *secrets.Vault) (*hosts.Service, error) { return nil, failure }
			case "jobs":
				startup.jobs = func(context.Context, jobs.Repository, *secrets.Vault) (*jobs.Service, error) { return nil, failure }
			case "notifications":
				startup.notifications = func(context.Context, notifications.Repository, *secrets.Vault) (*notifications.Service, error) {
					return nil, failure
				}
			case "official plugins":
				startup.pluginUpdates = func(string, string) (map[string][]byte, error) { return nil, failure }
			case "plugins":
				startup.plugins = func(context.Context, plugins.Config) (*plugins.Manager, error) { return nil, failure }
			case "executions":
				startup.executions = func(context.Context, execution.Repository, *secrets.Vault, *slog.Logger, int, bool) (*execution.Engine, error) {
					return nil, failure
				}
			case "handler":
				startup.handler = func(*auth.Service, httpserver.Config) (http.Handler, error) { return nil, failure }
			}
			err := runWithStartup(nil, strings.NewReader(""), &bytes.Buffer{}, startup)
			if !errors.Is(err, failure) {
				t.Fatal("startup failure was hidden or bypassed", stage, err)
			}
			if opened != nil {
				if _, err := opened.HasUsers(context.Background()); err == nil {
					t.Fatal("failed startup retained database pool")
				}
			}
			connection, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
			if err == nil {
				connection.Close()
				t.Fatal("failed startup retained listener")
			}
		})
	}
}

func TestExecutionShutdownCancelsServerStartup(t *testing.T) {
	startupConfiguration(t)
	startup := defaultStartup()
	start := startup.executions
	var engineContext context.Context
	startup.executions = func(ctx context.Context, db execution.Repository, vault *secrets.Vault, logger *slog.Logger, days int, skipApproval bool) (*execution.Engine, error) {
		engineContext = ctx
		engine, err := start(ctx, db, vault, logger, days, skipApproval)
		if err == nil {
			engine.Close()
		}
		return engine, err
	}
	handler := startup.handler
	startup.handler = func(a *auth.Service, c httpserver.Config) (http.Handler, error) {
		select {
		case <-engineContext.Done():
		case <-time.After(time.Second):
			return nil, errors.New("stopped engine did not cancel startup")
		}
		return handler(a, c)
	}
	if err := runWithStartup(nil, strings.NewReader(""), &bytes.Buffer{}, startup); err != nil {
		t.Fatal("engine shutdown did not finish server startup", err)
	}
}

func TestRegistrationRefusesNonTerminalAndUnavailableAccountLookup(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprint("closed=", closed), func(t *testing.T) {
			startupConfiguration(t)
			startup := defaultStartup()
			if closed {
				open := startup.database
				startup.database = func(ctx context.Context, c store.Config) (*store.Store, error) {
					db, err := open(ctx, c)
					if err == nil {
						db.Close()
					}
					return db, err
				}
			}
			var output bytes.Buffer
			if err := runWithStartup([]string{"register"}, strings.NewReader(""), &output, startup); err == nil {
				t.Fatal("registration accepted unusable input/storage")
			}
			if output.Len() != 0 {
				t.Fatal("unavailable registration prompted for secrets")
			}
		})
	}
}

func TestStartupUsesConfiguredSSHHostKeyApproval(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			startupConfiguration(t)
			file, err := os.OpenFile(os.Getenv("PIPED_ENV_FILE"), os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = fmt.Fprintf(file, "PIPED_SSH_HOST_KEY_APPROVAL=%t\n", enabled)
			closeErr := file.Close()
			if err != nil || closeErr != nil {
				t.Fatal(err, closeErr)
			}
			startup := defaultStartup()
			stopped := errors.New("fixture stops after checking execution configuration")
			called := false
			startup.executions = func(_ context.Context, _ execution.Repository, _ *secrets.Vault, _ *slog.Logger, _ int, skip bool) (*execution.Engine, error) {
				called = true
				if skip == enabled {
					t.Error("startup did not propagate configured host-key policy")
				}
				return nil, stopped
			}
			if err := runWithStartup(nil, strings.NewReader(""), &bytes.Buffer{}, startup); !errors.Is(err, stopped) || !called {
				t.Fatal("execution policy was not checked", err)
			}
		})
	}
}
