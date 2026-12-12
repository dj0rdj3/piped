package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Model the connection lifecycle, not SQL persistence. Real database suites
// validate vendor SQL; these tests ensure failures cannot leak a locked session
// into the pool or allow schema changes before acquiring the migration lock.
type protocolFixture struct {
	mu            sync.Mutex
	rowFailure    func(string, bool) error
	failure       func(string) error
	response      func(string) []driver.Value
	guardResponse func(string) []driver.Value
	calls         []string
	closes        int
}

func (p *protocolFixture) hit(operation string) error {
	p.mu.Lock()
	p.calls = append(p.calls, operation)
	p.mu.Unlock()
	if p.failure != nil {
		return p.failure(operation)
	}
	return nil
}
func (p *protocolFixture) Driver() driver.Driver            { return p }
func (p *protocolFixture) Open(string) (driver.Conn, error) { return p.Connect(context.Background()) }
func (p *protocolFixture) Connect(context.Context) (driver.Conn, error) {
	if err := p.hit("connect"); err != nil {
		return nil, err
	}
	return &protocolConnection{fixture: p}, nil
}

type protocolConnection struct{ fixture *protocolFixture }

func (c *protocolConnection) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (c *protocolConnection) Close() error { c.fixture.closes++; return nil }
func (c *protocolConnection) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *protocolConnection) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	if err := c.fixture.hit("begin"); err != nil {
		return nil, err
	}
	return protocolTransaction{c.fixture}, nil
}
func (c *protocolConnection) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if err := c.fixture.hit(q); err != nil {
		return nil, err
	}
	return driver.RowsAffected(1), nil
}
func (c *protocolConnection) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if err := c.fixture.hit(q); err != nil {
		return nil, err
	}
	value := []driver.Value{int64(1)}
	if c.fixture.response != nil {
		value = c.fixture.response(q)
	}
	if strings.Contains(q, "update_guard") {
		value = nil
		if strings.Contains(q, "COUNT(*)") {
			value = []driver.Value{int64(0)}
		}
		if c.fixture.guardResponse != nil {
			value = c.fixture.guardResponse(q)
		}
	}
	return &protocolRows{values: value, query: q, fixture: c.fixture}, nil
}

type protocolTransaction struct{ fixture *protocolFixture }

func (t protocolTransaction) Commit() error   { return t.fixture.hit("commit") }
func (t protocolTransaction) Rollback() error { return t.fixture.hit("rollback") }

type protocolRows struct {
	query   string
	fixture *protocolFixture
	values  []driver.Value
	read    bool
}

func (r *protocolRows) Columns() []string {
	if r.values == nil {
		return []string{"version", "checksum"}
	}
	columns := make([]string, len(r.values))
	for i := range columns {
		columns[i] = "fixture"
	}
	return columns
}
func (r *protocolRows) Close() error {
	if r.fixture.rowFailure != nil {
		return r.fixture.rowFailure(r.query, false)
	}
	return nil
}
func (r *protocolRows) Next(values []driver.Value) error {
	if r.read || r.values == nil {
		if r.fixture.rowFailure != nil {
			if err := r.fixture.rowFailure(r.query, true); err != nil {
				return err
			}
		}
		return io.EOF
	}
	r.read = true
	copy(values, r.values)
	return nil
}
func protocolStore(t *testing.T, dialect string, p *protocolFixture) *Store {
	t.Helper()
	pool := sql.OpenDB(p)
	t.Cleanup(func() { pool.Close() })
	return &Store{db: &database{DB: pool, dialect: dialect}}
}

func TestServerOwnershipAcquisitionFailuresDiscardPhysicalSession(t *testing.T) {
	for _, dialect := range []string{"postgres", "mysql", "mariadb"} {
		for _, scenario := range []string{"connect", "acquire", "not acquired", "identity", "success"} {
			t.Run(dialect+"/"+scenario, func(t *testing.T) {
				p := &protocolFixture{}
				p.failure = func(q string) error {
					if scenario == "connect" && q == "connect" || scenario == "acquire" && (strings.Contains(q, "pg_try_advisory_lock") || strings.Contains(q, "GET_LOCK")) || scenario == "identity" && (q == "SELECT pg_backend_pid()" || q == "SELECT CONNECTION_ID()") {
						return errors.New("private-fixture-connection")
					}
					return nil
				}
				p.response = func(q string) []driver.Value {
					if scenario == "not acquired" && (strings.Contains(q, "pg_try_advisory_lock") || strings.Contains(q, "GET_LOCK")) {
						return []driver.Value{false}
					}
					return []driver.Value{int64(1)}
				}
				s := protocolStore(t, dialect, p)
				owner, err := s.AcquireExecutionOwner(context.Background())
				if scenario == "success" {
					if err != nil || owner == nil || p.closes != 0 {
						t.Fatal("valid owner was not retained", err, p.closes)
					}
					if err := owner.Close(); err != nil || p.closes != 1 {
						t.Fatal("healthy owner did not close its physical session", err, p.closes)
					}
					return
				}
				if err == nil || owner != nil || strings.Contains(err.Error(), "private-fixture") {
					t.Fatal("unsafe acquisition failure", err)
				}
				expected := 1
				if scenario == "connect" {
					expected = 0
				}
				if p.closes != expected {
					t.Fatal("failed acquisition returned a locked connection to pool", p.closes)
				}
				if scenario == "not acquired" && !errors.Is(err, ErrExecutionOwned) {
					t.Fatal("contending controller was not identified", err)
				}
			})
		}
	}
}

func TestMigrationLockFailuresCannotApplySchemaOrReuseLockedConnection(t *testing.T) {
	for _, dialect := range []string{"postgres", "mysql", "mariadb"} {
		for _, scenario := range []string{"connect", "acquire", "not acquired", "begin", "metadata-release", "dispose", "success"} {
			if dialect == "postgres" && scenario == "not acquired" || dialect != "postgres" && scenario == "begin" {
				continue
			}
			t.Run(dialect+"/"+scenario, func(t *testing.T) {
				p := &protocolFixture{}
				p.response = func(q string) []driver.Value {
					if strings.HasPrefix(q, "SELECT COUNT(*) FROM information_schema.tables") {
						return []driver.Value{int64(0)}
					}
					if strings.Contains(q, "schema_migrations") {
						return nil
					}
					if scenario == "not acquired" {
						return []driver.Value{int64(0)}
					}
					return []driver.Value{int64(1)}
				}
				p.failure = func(q string) error {
					if scenario == "connect" && q == "connect" || scenario == "acquire" && (strings.Contains(q, "pg_advisory_lock(") || strings.Contains(q, "GET_LOCK(")) || scenario == "metadata-release" && (strings.Contains(q, "information_schema.tables") || strings.Contains(q, "pg_advisory_unlock(") || strings.Contains(q, "RELEASE_LOCK(")) || scenario == "begin" && q == "begin" {
						return errInjectedStorage
					}
					return nil
				}
				s := protocolStore(t, dialect, p)
				err := s.migrateServer(context.Background())
				success := scenario == "success" || scenario == "dispose"
				if (err == nil) != success {
					t.Fatal("migration outcome lost a storage or lock failure", err)
				}
				for _, q := range p.calls {
					if strings.HasPrefix(q, "CREATE ") && !success {
						t.Fatal("schema changed without a usable migration lock", q)
					}
				}
				if scenario == "metadata-release" || scenario == "dispose" || scenario == "acquire" || scenario == "not acquired" {
					expected := 1
					// Pending migrations discard the single session holding both locks.
					if p.closes != expected {
						t.Fatal("unconfirmed migration lock returned to pool", p.closes)
					}
				}
			})
		}
	}
}

func TestUnsafeOrUnavailableDurabilitySettingsPreventStartup(t *testing.T) {
	for _, dialect := range []string{"postgres", "mysql", "mariadb"} {
		for _, scenario := range []string{"unavailable", "disabled", "success"} {
			t.Run(dialect+"/"+scenario, func(t *testing.T) {
				p := &protocolFixture{response: func(string) []driver.Value {
					if scenario == "disabled" {
						return []driver.Value{"0"}
					}
					if dialect == "postgres" {
						return []driver.Value{"on"}
					}
					return []driver.Value{"1"}
				}}
				if scenario == "unavailable" {
					p.failure = func(string) error { return errors.New("private-fixture") }
				}
				err := protocolStore(t, dialect, p).verifyDurability(context.Background())
				if (err == nil) != (scenario == "success") || err != nil && strings.Contains(err.Error(), "private-fixture") {
					t.Fatal("unsafe durability outcome", err)
				}
			})
		}
	}
}

func TestClosedOwnerCannotClaimAnotherGeneration(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	owner, err := db.AcquireExecutionOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Claim(ctx); !errors.Is(err, ErrExecutionOwnershipLost) {
		t.Fatal("closed owner reclaimed execution generation", err)
	}
	select {
	case <-owner.Lost():
	default:
		t.Fatal("closed ownership did not announce loss")
	}
}

func TestOwnershipProbeFailureCannotPublishANewGeneration(t *testing.T) {
	for _, dialect := range []string{"postgres", "mysql", "mariadb"} {
		t.Run(dialect, func(t *testing.T) {
			probeReached := false
			p := &protocolFixture{
				response: func(query string) []driver.Value {
					if strings.Contains(query, "SELECT token FROM execution_ownership") {
						return []driver.Value{""}
					}
					return []driver.Value{int64(1)}
				},
				failure: func(query string) error {
					if strings.Contains(query, "pg_locks") || strings.Contains(query, "IS_USED_LOCK") {
						probeReached = true
						return errInjectedStorage
					}
					return nil
				},
			}
			owner, err := protocolStore(t, dialect, p).AcquireExecutionOwner(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close()
			if _, err := owner.Claim(context.Background()); !errors.Is(err, errInjectedStorage) {
				t.Fatal("ownership probe failure was not propagated", err)
			}
			if !probeReached || owner.claimed.Load() || !slices.Contains(p.calls, "rollback") {
				t.Fatal("unverified ownership did not roll back its claim", p.calls)
			}
			for _, query := range p.calls {
				if query == "commit" || strings.HasPrefix(query, "UPDATE execution_ownership") {
					t.Fatal("failed ownership probe published a new generation", query)
				}
			}
		})
	}
}

func TestInvalidOwnershipLocationIsRejected(t *testing.T) {
	db := openTest(t)
	if db.db.dialect != "sqlite" {
		t.Skip("SQLite path boundary")
	}
	db.sqliteDSN = "%invalid"
	if owner, err := db.AcquireExecutionOwner(context.Background()); owner != nil || err == nil {
		t.Fatal("invalid ownership URI accepted")
	}
	if release, err := lockSQLiteExecution("/path/that/does/not/exist/piped.db"); err == nil || release != nil {
		if release != nil {
			release()
		}
		t.Fatal("unavailable lock directory accepted")
	}
}

func TestServerInitializationFailuresClosePoolBeforeReturningStore(t *testing.T) {
	for _, phase := range []string{"durability", "migration", "host membership", "list metadata", "success"} {
		t.Run(phase, func(t *testing.T) {
			p := &protocolFixture{}
			p.response = func(q string) []driver.Value {
				switch {
				case q == "SHOW fsync":
					return []driver.Value{"on"}
				case strings.HasPrefix(q, "SELECT COUNT(*) FROM information_schema.tables"):
					return []driver.Value{int64(0)}
				case strings.Contains(q, "schema_migrations"):
					return nil
				case strings.Contains(q, "version = 2"):
					return []driver.Value{int64(2)}
				case strings.Contains(q, "version = 1"):
					return []driver.Value{int64(1)}
				default:
					return []driver.Value{int64(1)}
				}
			}
			p.failure = func(q string) error {
				if phase == "durability" && q == "SHOW fsync" || phase == "migration" && strings.Contains(q, "pg_advisory_lock(") || phase == "host membership" && strings.Contains(q, "SELECT version FROM list_state WHERE version = 2") || phase == "list metadata" && strings.Contains(q, "SELECT version FROM list_state WHERE version = 1") {
					return errInjectedStorage
				}
				return nil
			}
			original := postgresAdapter.open
			postgresAdapter.open = func(Config) (*sql.DB, error) { return sql.OpenDB(p), nil }
			defer func() { postgresAdapter.open = original }()
			s, err := OpenDatabase(context.Background(), Config{Driver: "postgres", DSN: "isolated-protocol-fixture"})
			if phase == "success" {
				if err != nil || s == nil {
					t.Fatal("valid initialization failed", err)
				}
				s.Close()
				return
			}
			expectedCloses := 1
			if phase == "host membership" || phase == "list metadata" {
				expectedCloses = 2
			}
			if err == nil || s != nil || p.closes != expectedCloses {
				if s != nil {
					s.Close()
				}
				t.Fatal("failed initialization leaked usable store or connection", phase, err, p.closes)
			}
		})
	}
}

func TestServerWriterLockFailureCannotBeginPrivilegedOperation(t *testing.T) {
	for _, dialect := range []string{"postgres", "mysql", "mariadb"} {
		t.Run(dialect, func(t *testing.T) {
			p := &protocolFixture{failure: func(query string) error {
				if strings.Contains(query, "FROM store_lock") {
					return errInjectedStorage
				}
				return nil
			}}
			s := protocolStore(t, dialect, p)
			tx, err := s.db.BeginTx(context.Background(), nil)
			if tx != nil || !errors.Is(err, errInjectedStorage) {
				t.Fatal("failed writer lock returned transaction", err)
			}
			if len(p.calls) == 0 || p.calls[len(p.calls)-1] != "rollback" {
				t.Fatal("failed lock did not release transaction", p.calls)
			}
		})
	}
}

func TestHostTagReaderRejectsForeignOwnerWithoutAssignment(t *testing.T) {
	p := &protocolFixture{response: func(string) []driver.Value { return []driver.Value{"other-host", "private-tag"} }}
	s := protocolStore(t, "sqlite", p)
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	hosts := []Host{{ID: "expected-host"}}
	if err := readHostTags(context.Background(), tx, hosts); err == nil || len(hosts[0].Tags) != 0 {
		t.Fatal("foreign tag was assigned to requested host", hosts, err)
	}
}

func TestCompletedOutputCompressionHonorsCancellationAfterSelectingHost(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &protocolFixture{response: func(string) []driver.Value { return []driver.Value{"run", "host"} }}
	p.rowFailure = func(query string, iteration bool) error {
		if strings.Contains(query, "FROM run_output o") && strings.Contains(query, "JOIN run_hosts h") && !iteration {
			cancel()
		}
		return nil
	}
	s := protocolStore(t, "sqlite", p)
	if err := s.CompressCompletedOutput(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled archive scan continued or hid cancellation", err)
	}
}

func TestReclamationCancellationStopsRepeatingServerCancelRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	interrupt, stopInterrupt := context.WithCancel(context.Background())
	defer stopInterrupt()
	requested := make(chan struct{})
	p := &protocolFixture{failure: func(query string) error {
		if strings.HasPrefix(query, "SELECT pg_cancel_backend(") {
			cancel()
			close(requested)
		}
		return nil
	}}
	s := protocolStore(t, "postgres", p)
	conn, err := s.db.DB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stop, err := s.interruptServerReclamation(ctx, interrupt, conn)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	stopInterrupt()
	select {
	case <-requested:
	case <-time.After(time.Second):
		t.Fatal("interruption did not reach owned server cancellation")
	}
	// Wait beyond multiple retry intervals before joining the helper.
	time.Sleep(30 * time.Millisecond)
	p.mu.Lock()
	calls := slices.Clone(p.calls)
	p.mu.Unlock()
	requests := 0
	for _, query := range calls {
		if strings.HasPrefix(query, "SELECT pg_cancel_backend(") {
			requests++
		}
	}
	if requests != 1 {
		t.Fatal("cancelled reclamation kept sending cancel requests", requests)
	}
}
