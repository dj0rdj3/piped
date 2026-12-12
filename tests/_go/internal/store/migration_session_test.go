package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"piped/tests/testdatabase"
)

type migrationFaultConnector struct {
	driver.Connector
	beforeDDL func(context.Context) error
}

func (connector migrationFaultConnector) Connect(ctx context.Context) (driver.Conn, error) {
	connection, err := connector.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return migrationFaultConnection{Conn: connection, beforeDDL: connector.beforeDDL}, nil
}

type migrationFaultConnection struct {
	driver.Conn
	beforeDDL func(context.Context) error
}

func (connection migrationFaultConnection) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	return connection.Conn.(driver.ConnBeginTx).BeginTx(ctx, options)
}

func (connection migrationFaultConnection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return connection.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (connection migrationFaultConnection) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "CREATE INDEX runs_retention") {
		if err := connection.beforeDDL(ctx); err != nil {
			return nil, err
		}
	}
	return connection.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func TestMigrationSessionLossStopsDDLBeforeAnotherControllerCanRun(t *testing.T) {
	ctx := context.Background()
	dialect, dsn := testdatabase.Settings(t)
	if dialect == "sqlite" {
		t.Skip("server SQL sessions only; SQLite ownership is an inode lock")
	}
	settings := Config{Driver: dialect, DSN: dsn}
	db, err := OpenDatabase(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// A controller can have completed schema initialization before being
	// scheduled again to acquire execution ownership. Keep that real store open.
	competitor, err := OpenDatabase(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer competitor.Close()
	original := db.db.DB
	dropIndex := "DROP INDEX runs_retention"
	if dialect != "postgres" {
		dropIndex += " ON runs"
	}
	if _, err := original.ExecContext(ctx, dropIndex); err != nil {
		t.Fatal(err)
	}
	if _, err := original.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version >= 36"); err != nil {
		t.Fatal(err)
	}
	var connector driver.Connector
	if dialect == "postgres" {
		parsed, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatal("private fixture DSN could not be parsed")
		}
		connector = stdlib.GetConnector(*parsed)
	} else {
		connector, err = mysqlConnector(settings)
		if err != nil {
			t.Fatal(err)
		}
	}
	var activeOwner *ExecutionOwner
	defer func() {
		if activeOwner != nil {
			activeOwner.Close()
		}
	}()
	reached := false
	var setupErr error
	pool := sql.OpenDB(migrationFaultConnector{Connector: connector, beforeDDL: func(ctx context.Context) error {
		reached = true
		var session int64
		if dialect == "postgres" {
			setupErr = original.QueryRowContext(ctx, `SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND classid::bigint * 4294967296 + objid::bigint = 7069706565`).Scan(&session)
			if setupErr == nil {
				var terminated bool
				setupErr = original.QueryRowContext(ctx, "SELECT pg_terminate_backend($1, 1000)", session).Scan(&terminated)
				if setupErr == nil && !terminated {
					setupErr = errors.New("isolated lock session did not terminate")
				}
			}
		} else {
			setupErr = original.QueryRowContext(ctx, `SELECT IS_USED_LOCK(SHA2(CONCAT(DATABASE(), '.piped.execution'), 256))`).Scan(&session)
			if setupErr == nil {
				_, setupErr = original.ExecContext(ctx, "KILL CONNECTION "+strconv.FormatInt(session, 10))
			}
		}
		if setupErr != nil {
			return setupErr
		}
		deadline := time.Now().Add(time.Second)
		for {
			activeOwner, setupErr = competitor.AcquireExecutionOwner(ctx)
			if !errors.Is(setupErr, ErrExecutionOwned) || time.Now().After(deadline) {
				return setupErr
			}
			time.Sleep(time.Millisecond)
		}
	}})
	defer pool.Close()
	db.db.DB = pool
	migrationErr := db.migrate(ctx)
	db.db.DB = original
	if !reached || setupErr != nil || activeOwner == nil {
		t.Fatal("session-loss scenario was not reached", reached, setupErr)
	}
	if migrationErr == nil {
		t.Fatal("migration committed after its execution-lock session died")
	}
	indexQuery := "SELECT COUNT(*) FROM pg_indexes WHERE tablename = 'runs' AND indexname = 'runs_retention'"
	if dialect != "postgres" {
		indexQuery = "SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'runs' AND index_name = 'runs_retention'"
	}
	var indexes int
	if err := original.QueryRowContext(ctx, indexQuery).Scan(&indexes); err != nil || indexes != 0 {
		t.Fatal("DDL ran after exclusion was lost", indexes, err)
	}
	var applied int
	if err := original.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = 36 AND checksum <> 'pending'").Scan(&applied); err != nil || applied != 0 {
		t.Fatal("failed migration was recorded as applied", applied, err)
	}
}
