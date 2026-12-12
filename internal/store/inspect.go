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
	storage, err := openInspection(settings)
	if err != nil {
		return DatabaseVersion{}, err
	}
	defer storage.db.Close()
	version, err := storage.DatabaseVersion(ctx)
	if err != nil && storage.db.dialect != "sqlite" {
		return DatabaseVersion{}, errors.New("database inspection failed; check the destination configuration, availability and migration history")
	}
	return version, err
}

func openInspection(settings Config) (*Store, error) {
	driver := settings.Driver
	if driver == "" {
		driver = "sqlite"
	}
	var db *sql.DB
	var err error
	if driver == "sqlite" {
		filename, _, err := inspectionFile(settings)
		if err != nil {
			return nil, err
		}
		location := url.URL{Scheme: "file", Path: filename, RawQuery: "mode=ro"}
		db, err = sql.Open("sqlite", location.String())
	} else {
		adapter := adapterFor(driver)
		if adapter == nil {
			return nil, errors.New("unsupported database driver")
		}
		db, err = adapter.open(settings)
	}
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return &Store{db: &database{DB: db, dialect: driver}}, nil
}

func inspectionFile(settings Config) (string, os.FileInfo, error) {
	if settings.DSN != "" {
		return "", nil, errors.New("SQLite uses a database path, not a DSN")
	}
	filename, err := filepath.Abs(settings.Path)
	if err != nil {
		return "", nil, err
	}
	info, err := os.Lstat(filename)
	if err != nil {
		return "", nil, err
	}
	directory, err := os.Stat(filepath.Dir(filename))
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || directory.Mode().Perm()&0077 != 0 {
		return "", nil, errors.New("database inspection requires a private regular file and directory")
	}
	return filename, info, nil
}

// InspectSnapshotSize reads storage metadata without migrating or scanning user
// rows. It is an estimate for checkpoint headroom, not an export-size promise.
func InspectSnapshotSize(ctx context.Context, settings Config) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if settings.Driver == "" || settings.Driver == "sqlite" {
		filename, info, err := inspectionFile(settings)
		if err != nil {
			return 0, errors.New("checkpoint database size could not be inspected")
		}
		// Opening even a read-only SQLite connection can create WAL sidecars.
		// Allocated database and WAL lengths are a conservative estimate without
		// opening SQL, scanning rows, or ignoring active WAL records.
		size := uint64(info.Size()) // #nosec G115 -- Regular local files have nonnegative lengths.
		wal, err := os.Lstat(filename + "-wal")
		if errors.Is(err, os.ErrNotExist) {
			return size, nil
		}
		if err != nil || !wal.Mode().IsRegular() || wal.Mode().Perm()&0077 != 0 {
			return 0, errors.New("checkpoint database WAL metadata could not be inspected")
		}
		return size + uint64(wal.Size()), nil // #nosec G115 -- Regular local files have nonnegative lengths; two int64 file lengths fit uint64.
	}
	ctx, cancel := context.WithTimeout(ctx, lifecycle.StorageTimeout)
	defer cancel()
	storage, err := openInspection(settings)
	if err != nil {
		return 0, errors.New("checkpoint database size could not be inspected")
	}
	defer storage.db.Close()
	arguments := []any{}
	for _, table := range snapshotTables {
		arguments = append(arguments, table.name)
	}
	query := `SELECT COALESCE(SUM(data_length + index_length), 0) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name IN (` + placeholders(len(arguments)) + `)`
	if storage.db.dialect == "postgres" {
		query = `SELECT COALESCE(SUM(pg_total_relation_size(c.oid)), 0) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = current_schema() AND c.relname IN (` + placeholders(len(arguments)) + `)`
	}
	var size int64
	if err := storage.db.QueryRowContext(ctx, query, arguments...).Scan(&size); err != nil || size < 0 {
		return 0, errors.New("checkpoint database size could not be inspected")
	}
	return uint64(size), nil
}
