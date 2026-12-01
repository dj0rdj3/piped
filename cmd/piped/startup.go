package main

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"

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
	"piped/web"
)

// Startup owns resource acquisition and cleanup. Constructor dependencies are
// private so failure tests can check cleanup without process-wide replacements.
type startupDependencies struct {
	database      func(context.Context, store.Config) (*store.Store, error)
	assets        func() (fs.FS, error)
	credentials   func(context.Context, *store.Store, *secrets.Vault) (*credentials.Service, error)
	hosts         func(context.Context, *store.Store, *secrets.Vault) (*hosts.Service, error)
	jobs          func(context.Context, *store.Store, *secrets.Vault) (*jobs.Service, error)
	notifications func(context.Context, *store.Store, *secrets.Vault) (*notifications.Service, error)
	plugins       func(context.Context, plugins.Config) (*plugins.Manager, error)
	executions    func(context.Context, *store.Store, *secrets.Vault, *slog.Logger, int) (*execution.Engine, error)
	handler       func(*auth.Service, httpserver.Config) (http.Handler, error)
}

func defaultStartup() startupDependencies {
	return startupDependencies{
		database:      store.OpenDatabase,
		assets:        web.Assets,
		credentials:   credentials.New,
		hosts:         hosts.New,
		jobs:          jobs.New,
		notifications: notifications.New,
		plugins:       plugins.New,
		executions:    execution.New,
		handler:       httpserver.New,
	}
}
