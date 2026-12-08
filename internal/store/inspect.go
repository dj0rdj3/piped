package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	"piped/internal/lifecycle"
)

// InspectDatabaseVersion never creates a database or applies migrations. A
// status command must remain safe to run with an older/newer executable.
func InspectDatabaseVersion(ctx context.Context, settings Config) (DatabaseVersion, error) {
	ctx, cancel := context.WithTimeout(ctx, lifecycle.StorageTimeout)
	defer cancel()
	driver := settings.Driver
	if driver == "" {
		driver = "sqlite"
	}
	var db *sql.DB
	var err error
	if driver == "sqlite" {
		if settings.DSN != "" {
			return DatabaseVersion{}, errors.New("SQLite uses a database path, not a DSN")
		}
		filename, err := filepath.Abs(settings.Path)
		if err != nil {
			return DatabaseVersion{}, err
		}
		info, err := os.Lstat(filename)
		if err != nil {
			return DatabaseVersion{}, err
		}
		directory, err := os.Stat(filepath.Dir(filename))
		if err != nil {
			return DatabaseVersion{}, err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || directory.Mode().Perm()&0077 != 0 {
			return DatabaseVersion{}, errors.New("database inspection requires a private regular file and directory")
		}
		location := url.URL{Scheme: "file", Path: filename, RawQuery: "mode=ro"}
		db, err = sql.Open("sqlite", location.String())
	} else {
		adapter := adapterFor(driver)
		if adapter == nil {
			return DatabaseVersion{}, errors.New("unsupported database driver")
		}
		db, err = adapter.open(settings)
	}
	if err != nil {
		return DatabaseVersion{}, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	storage := &Store{db: &database{DB: db, dialect: driver}}
	version, err := storage.DatabaseVersion(ctx)
	if err != nil && driver != "sqlite" {
		return DatabaseVersion{}, errors.New("database inspection failed; check the destination configuration, availability and migration history")
	}
	return version, err
}
