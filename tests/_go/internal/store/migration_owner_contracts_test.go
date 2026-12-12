package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

func TestMigrationOwnershipMetadataFailuresCannotAcquireOrChangeSchema(t *testing.T) {
	for _, scenario := range []string{"catalog query", "catalog missing", "catalog type", "catalog close", "definitions", "count query", "count missing", "count type", "count close"} {
		t.Run(scenario, func(t *testing.T) {
			reached := false
			p := &protocolFixture{}
			isTarget := func(query string) bool {
				if strings.HasPrefix(scenario, "count") {
					return query == "SELECT COUNT(*) FROM schema_migrations"
				}
				return strings.Contains(query, "information_schema.tables")
			}
			p.response = func(query string) []driver.Value {
				if isTarget(query) {
					reached = true
					if strings.HasSuffix(scenario, "missing") {
						return nil
					}
					if strings.HasSuffix(scenario, "type") {
						return []driver.Value{"invalid-count"}
					}
				}
				return []driver.Value{int64(1)}
			}
			p.failure = func(query string) error {
				if isTarget(query) && strings.HasSuffix(scenario, "query") {
					reached = true
					return errInjectedStorage
				}
				return nil
			}
			p.rowFailure = func(query string, reading bool) error {
				if isTarget(query) && !reading && strings.HasSuffix(scenario, "close") {
					reached = true
					return errInjectedStorage
				}
				return nil
			}
			var definitions fs.FS = migrations
			if scenario == "definitions" {
				definitions = fstest.MapFS{}
			}
			s := protocolStore(t, "postgres", p)
			pending, err := s.migrationRequired(context.Background(), s.db, definitions)
			if err == nil || pending || !reached {
				t.Fatal("migration continued after failed metadata validation", scenario, reached, err)
			}
			for _, query := range p.calls {
				if strings.Contains(query, "pg_try_advisory_lock") || strings.HasPrefix(query, "CREATE ") || strings.HasPrefix(query, "INSERT ") {
					t.Fatal("invalid metadata acquired execution authority or changed schema", query)
				}
			}
		})
	}
}

type migrationSessionRecorder struct {
	*protocolFixture
	next  int
	owner int
	ddl   []int
}

func (recorder *migrationSessionRecorder) Connect(ctx context.Context) (driver.Conn, error) {
	connection, err := recorder.protocolFixture.Connect(ctx)
	if err != nil {
		return nil, err
	}
	recorder.next++
	return migrationRecordedConnection{protocolConnection: connection.(*protocolConnection), recorder: recorder, session: recorder.next}, nil
}

type migrationRecordedConnection struct {
	*protocolConnection
	recorder *migrationSessionRecorder
	session  int
}

func (connection migrationRecordedConnection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "pg_try_advisory_lock") || strings.Contains(query, ".piped.execution") {
		connection.recorder.owner = connection.session
	}
	return connection.protocolConnection.QueryContext(ctx, query, args)
}

func (connection migrationRecordedConnection) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.HasPrefix(query, "CREATE ") {
		connection.recorder.ddl = append(connection.recorder.ddl, connection.session)
	}
	return connection.protocolConnection.ExecContext(ctx, query, args)
}

func TestMigrationExecutionLockAndDDLUseTheSamePhysicalSession(t *testing.T) {
	for _, dialect := range []string{"postgres", "mysql", "mariadb"} {
		t.Run(dialect, func(t *testing.T) {
			fixture := &protocolFixture{response: func(query string) []driver.Value {
				if strings.Contains(query, "information_schema.tables") {
					return []driver.Value{int64(0)}
				}
				if query == "SELECT version, checksum FROM schema_migrations ORDER BY version" {
					return nil
				}
				return []driver.Value{int64(1)}
			}}
			recorder := &migrationSessionRecorder{protocolFixture: fixture}
			pool := sql.OpenDB(recorder)
			defer pool.Close()
			db := &Store{db: &database{DB: pool, dialect: dialect}}
			if err := db.migrate(context.Background()); err != nil {
				t.Fatal(err)
			}
			if recorder.owner == 0 || len(recorder.ddl) == 0 {
				t.Fatal("fixture did not observe execution locking and DDL")
			}
			for _, session := range recorder.ddl {
				if session != recorder.owner {
					t.Fatal("DDL can outlive the execution-lock connection", recorder.owner, session)
				}
			}
			if fixture.closes != 1 {
				t.Fatal("migration left its locked physical connection in the pool", fixture.closes)
			}
		})
	}
}

func TestMigrationExecutionLockFailureDiscardsTheSharedSessionBeforeDDL(t *testing.T) {
	for _, dialect := range []string{"postgres", "mysql", "mariadb"} {
		t.Run(dialect, func(t *testing.T) {
			reached := false
			p := &protocolFixture{response: func(query string) []driver.Value {
				if strings.Contains(query, "information_schema.tables") {
					return []driver.Value{int64(0)}
				}
				return []driver.Value{int64(1)}
			}}
			p.failure = func(query string) error {
				if strings.Contains(query, "pg_try_advisory_lock") || strings.Contains(query, ".piped.execution") {
					reached = true
					return errInjectedStorage
				}
				return nil
			}
			if err := protocolStore(t, dialect, p).migrate(context.Background()); err == nil || !reached || p.closes != 1 {
				t.Fatal("unconfirmed execution lock was reused", reached, p.closes, err)
			}
			for _, query := range p.calls {
				if strings.HasPrefix(query, "CREATE ") || query == "begin" {
					t.Fatal("failed execution locking reached DDL", query)
				}
			}
		})
	}
}

func TestServerMigrationRefusesAnExistingExecutionSessionBeforeDDL(t *testing.T) {
	p := &protocolFixture{response: func(query string) []driver.Value {
		if strings.Contains(query, "information_schema.tables") {
			return []driver.Value{int64(0)}
		}
		if strings.Contains(query, "pg_try_advisory_lock") {
			return []driver.Value{false}
		}
		return []driver.Value{int64(1)}
	}}
	s := protocolStore(t, "postgres", p)
	if err := s.migrateServer(context.Background()); !errors.Is(err, ErrExecutionOwned) {
		t.Fatal("migration failed to respect the execution session", err)
	}
	for _, query := range p.calls {
		if strings.HasPrefix(query, "CREATE ") || strings.HasPrefix(query, "INSERT ") || query == "begin" {
			t.Fatal("migration changed an owned database", query)
		}
	}
}
