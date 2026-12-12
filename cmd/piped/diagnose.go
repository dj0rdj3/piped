package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"time"

	"piped/internal/capacity"
	"piped/internal/config"
	"piped/internal/store"
	"piped/internal/update"
)

type diagnosticCheck struct {
	OK   bool   `json:"ok"`
	Code string `json:"code"`
}

type diagnosticReport struct {
	Version           string          `json:"version"`
	Configuration     diagnosticCheck `json:"configuration"`
	Database          diagnosticCheck `json:"database"`
	Storage           diagnosticCheck `json:"storage"`
	Server            diagnosticCheck `json:"server"`
	DatabaseDriver    string          `json:"database_driver,omitempty"`
	PendingMigrations int             `json:"pending_migrations,omitempty"`
	ApprovedPlugins   int             `json:"approved_plugins"`
	MinimumFreeMiB    uint32          `json:"minimum_free_mib"`
	AvailableFreeMiB  *uint64         `json:"available_free_mib,omitempty"`
}

type diagnosticDependencies struct {
	configuration func(string) (*config.Configuration, error)
	database      func(context.Context, store.Config) (store.DatabaseVersion, error)
	storage       func(context.Context, uint32, ...string) capacity.State
	ready         func(context.Context, string, string) error
}

func diagnose(ctx context.Context, path string, output io.Writer) error {
	return runDiagnostics(ctx, path, output, diagnosticDependencies{
		configuration: config.LoadConfiguration,
		database:      store.InspectDatabaseVersion,
		storage:       capacity.Inspect,
		ready:         update.Healthcheck,
	})
}

func runDiagnostics(ctx context.Context, path string, output io.Writer, dependencies diagnosticDependencies) error {
	report := diagnosticReport{Version: update.Version}
	report.Database.Code, report.Storage.Code, report.Server.Code = "not_checked", "not_checked", "not_checked"
	settings, err := dependencies.configuration(path)
	if err != nil {
		report.Configuration.Code = "configuration_invalid"
	} else {
		report.Configuration = diagnosticCheck{true, "ok"}
		report.DatabaseDriver = settings.DatabaseDriver
		report.ApprovedPlugins = len(settings.PluginApprovals)
		report.MinimumFreeMiB = settings.MinimumFreeDiskMiB
		paths := []string{settings.DataDirectory, settings.PluginDataDirectory}
		if settings.DatabaseDriver == "sqlite" {
			paths = append(paths, filepath.Dir(settings.DatabasePath))
		}
		probe, cancel := context.WithTimeout(ctx, time.Second)
		state := dependencies.storage(probe, settings.MinimumFreeDiskMiB, paths...)
		cancel()
		report.Storage = diagnosticCheck{state.Known && !state.Limited, "storage_unavailable"}
		if settings.MinimumFreeDiskMiB == 0 {
			report.Storage = diagnosticCheck{true, "capacity_check_disabled"}
		} else if state.Known {
			report.AvailableFreeMiB = &state.AvailableMiB
			if state.Limited {
				report.Storage.Code = "storage_low"
			} else {
				report.Storage.Code = "ok"
			}
		}
		version, err := dependencies.database(ctx, store.Config{Driver: settings.DatabaseDriver, Path: settings.DatabasePath, DSN: settings.DatabaseDSN})
		report.Database = diagnosticCheck{err == nil && version.Pending == 0, "database_unavailable"}
		if err == nil {
			report.PendingMigrations = version.Pending
			report.Database.Code = "ok"
			if version.Pending != 0 {
				report.Database.Code = "migrations_pending"
			}
		}
		report.Server = diagnosticCheck{dependencies.ready(ctx, settings.ListenAddress, update.Version) == nil, "server_not_ready_or_version_mismatch"}
		if report.Server.OK {
			report.Server.Code = "ok"
		}
	}
	// Whitelist output fields and fixed codes. In particular, never encode the
	// configuration, DSN, paths, addresses, keys, plugin names or underlying errors.
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return err
	}
	if !report.Configuration.OK || !report.Database.OK || !report.Storage.OK || !report.Server.OK {
		return errors.New("diagnostics found a problem; see the reported codes")
	}
	return nil
}
