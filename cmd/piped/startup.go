package main

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"os"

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
	"piped/internal/update"
	"piped/web"
)

// Startup owns resource acquisition and cleanup. Constructor dependencies are
// private so failure tests can check cleanup without process-wide replacements.
type startupDependencies struct {
	schema        func() (string, error)
	executable    func() (string, error)
	supervise     func(context.Context, string, string, string, []string) error
	database      func(context.Context, store.Config) (*store.Store, error)
	assets        func() (fs.FS, error)
	credentials   func(context.Context, credentials.Repository, *secrets.Vault) (*credentials.Service, error)
	hosts         func(context.Context, hosts.Repository, *secrets.Vault) (*hosts.Service, error)
	jobs          func(context.Context, jobs.Repository, *secrets.Vault) (*jobs.Service, error)
	notifications func(context.Context, notifications.Repository, *secrets.Vault) (*notifications.Service, error)
	plugins       func(context.Context, plugins.Config) (*plugins.Manager, error)
	pluginUpdates func(string, string) (map[string][]byte, error)
	executions    func(context.Context, execution.Repository, *secrets.Vault, *slog.Logger, int, bool) (*execution.Engine, error)
	handler       func(*auth.Service, httpserver.Config) (http.Handler, error)
}

func defaultStartup() startupDependencies {
	return startupDependencies{
		schema:        store.SchemaFingerprint,
		executable:    os.Executable,
		supervise:     update.Supervise,
		database:      store.OpenDatabase,
		assets:        web.Assets,
		credentials:   credentials.New,
		hosts:         hosts.New,
		jobs:          jobs.New,
		notifications: notifications.New,
		plugins:       plugins.New,
		pluginUpdates: update.OfficialPluginUpdates,
		executions:    execution.New,
		handler:       httpserver.New,
	}
}
