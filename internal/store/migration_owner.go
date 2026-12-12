package store

import (
	"context"
	"errors"
	"io/fs"
)

// The migration transaction/session lock serializes schema readers. Pending
// changes additionally hold the execution lock through COMMIT, so a running
// controller and a new controller cannot overlap schema changes. Unchanged
// schemas remain accessible to ordinary CLI commands while a server is running.
func (s *Store) migrationRequired(ctx context.Context, conn migrationConnection, definitions fs.FS) (bool, error) {
	exists, err := s.hasMigrationHistory(ctx, conn)
	if err != nil {
		return false, err
	}
	if exists {
		directory := "migrations/" + s.db.dialect
		if s.db.dialect == "mysql" || s.db.dialect == "mariadb" {
			directory = "migrations/mysql"
		}
		entries, err := fs.ReadDir(definitions, directory)
		if err != nil {
			return false, err
		}
		count, err := migrationCount(ctx, conn, "SELECT COUNT(*) FROM schema_migrations")
		if err != nil {
			return false, err
		}
		if count == len(entries) {
			// applyMigrationFiles still validates every version and checksum.
			return false, nil
		}
	}
	return true, nil
}

func (s *Store) hasMigrationHistory(ctx context.Context, conn migrationConnection) (bool, error) {
	query := "SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'schema_migrations'"
	if s.db.dialect == "postgres" {
		query = "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'schema_migrations' AND table_type = 'BASE TABLE'"
	} else if s.db.dialect != "sqlite" {
		query = "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'schema_migrations' AND table_type = 'BASE TABLE'"
	}
	count, err := migrationCount(ctx, conn, query)
	return count != 0, err
}

func migrationCount(ctx context.Context, conn migrationConnection, query string) (int, error) {
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		return 0, errors.Join(errors.New("database migration metadata is unavailable"), rows.Err(), rows.Close())
	}
	var count int
	if err := rows.Scan(&count); err != nil {
		return 0, err
	}
	return count, errors.Join(rows.Err(), rows.Close())
}
