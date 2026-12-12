package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io/fs"
	"os"
)

func openCheckpointStore(ctx context.Context, settings Config) (*Store, error) {
	if settings.Driver == "" || settings.Driver == "sqlite" {
		if settings.DSN != "" {
			return nil, errors.New("SQLite uses a database path, not a DSN")
		}
		if _, err := os.Lstat(settings.Path); err != nil {
			return nil, err
		}
		return openSQLite(ctx, settings.Path, false)
	}
	adapter := adapterFor(settings.Driver)
	if adapter == nil || adapter.open == nil {
		return nil, errors.New("unsupported database driver")
	}
	pool, err := adapter.open(settings)
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	storage := &Store{db: &database{DB: pool, dialect: settings.Driver}}
	if err := pool.PingContext(ctx); err != nil {
		_ = pool.Close()
		return nil, errors.New("update checkpoint database connection failed")
	}
	if err := storage.verifyDurability(ctx); err != nil {
		_ = pool.Close()
		return nil, err
	}
	return storage, nil
}

// Both session locks and every DDL statement use this physical connection.
// The persistent guard survives session loss, including MySQL's implicit DDL
// commits; a different process cannot bootstrap a partially restored database.
func (s *Store) checkpointConnection(ctx context.Context, action func(*sql.Conn) error) error {
	if s.db.dialect == "sqlite" {
		owner, err := s.acquireExecutionOwner(ctx, false)
		if err != nil {
			return err
		}
		defer owner.Close()
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if s.db.dialect != "sqlite" {
		defer func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }) }()
		if s.db.dialect == "postgres" {
			if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock(7069706564)"); err != nil {
				return err
			}
		} else {
			var acquired bool
			if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(SHA2(CONCAT(DATABASE(), '.piped.migrations'), 256), 25)").Scan(&acquired); err != nil {
				return err
			}
			if !acquired {
				return errors.New("update checkpoint migration lock is unavailable")
			}
		}
		var acquired bool
		if err := conn.QueryRowContext(ctx, s.db.adapter().owner.acquire).Scan(&acquired); err != nil {
			return err
		}
		if !acquired {
			return ErrExecutionOwned
		}
	}
	if err := s.db.checkUpdateGuard(ctx, conn); err != nil {
		return err
	}
	return action(conn)
}

// A rollback runs the original, checksummed migration prefix. The guard table
// stays in place throughout restoration and keeps its original checksum entry.
type checkpointMigrationFiles struct {
	fs.FS
	directory string
	count     int
}

func (files checkpointMigrationFiles) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(files.FS, name)
	if err != nil || name != files.directory {
		return entries, err
	}
	if files.count < 1 || files.count > len(entries) {
		return nil, errors.New("invalid checkpoint migration prefix")
	}
	return entries[:files.count], nil
}
