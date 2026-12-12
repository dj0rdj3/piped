// Package store owns database initialization, migrations, and persistent accounts.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	"piped/internal/access"
	"piped/internal/problem"
)

//go:embed migrations/sqlite/*.sql migrations/postgres/*.sql migrations/mysql/*.sql
var migrations embed.FS

var (
	ErrNotFound     = problem.ErrNotFound
	ErrConflict     = problem.New(problem.Conflict, "username already exists")
	ErrInitialized  = errors.New("administrator already initialized")
	ErrUnauthorized = access.ErrUnauthorized
	ErrForbidden    = access.ErrForbidden
	ErrLastUser     = problem.New(problem.Conflict, "cannot delete the last user")
)

type Store struct {
	db               *database
	sqliteDSN        string
	restoreOperation string
	runListenersMu   sync.Mutex
	runListeners     map[runWatchKey]map[chan struct{}]struct{}
}

func Open(ctx context.Context, filename string) (*Store, error) {
	return openSQLite(ctx, filename, true)
}

// Checkpoint recovery opens the existing file without running newer migrations.
// File permissions, WAL and FULL durability are identical in both paths.
func openSQLite(ctx context.Context, filename string, initialize bool) (*Store, error) {
	abs, err := filepath.Abs(filename)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("database directory must be private (chmod 700)")
	}
	if info, err := os.Lstat(abs); err == nil {
		if !info.Mode().IsRegular() {
			return nil, errors.New("database must be a regular file, not a symlink")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 -- Operator-configured database in a verified private directory; existing non-regular files are rejected.
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs}
	q := u.Query()
	q.Add("_pragma", "auto_vacuum(INCREMENTAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Set("_txlock", "immediate")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	var s *Store
	if err == nil {
		// A single connection serializes SQLite writes for this small-team workload.
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		s = &Store{db: &database{DB: db, dialect: "sqlite"}, sqliteDSN: u.String()}
		if initialize {
			err = s.initialize(ctx)
		} else {
			err = db.PingContext(ctx)
		}
	}
	if err != nil {
		if db != nil {
			_ = db.Close()
		}
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) HasUsers(ctx context.Context) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users)").Scan(&exists)
	return exists, err
}

func (s *Store) migrate(ctx context.Context) error {
	if s.db.dialect != "sqlite" {
		return s.migrateServer(ctx)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.db.checkMigrationGuard(ctx, tx); err != nil {
		return err
	}
	pending, err := s.migrationRequired(ctx, tx, migrations)
	if err != nil {
		return err
	}
	if pending {
		// The transaction already checked checkpoint authority while holding the
		// SQLite connection; acquiring its inode lock must not query that pool.
		owner, err := s.acquireExecutionOwner(ctx, false)
		if err != nil {
			return err
		}
		defer owner.Close()
	}
	if err := s.applyMigrations(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
