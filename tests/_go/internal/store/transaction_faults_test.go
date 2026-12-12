package store

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"piped/internal/problem"
	"piped/internal/secrets"
)

var errInjectedStorage = errors.New("injected storage failure")

// Enumerate the I/O boundaries of a successful operation, then fail each one
// before execution. The oracle is transaction atomicity, independent of the SQL
// implementation: failure must be reported and every persisted row preserved.
type storageFault struct {
	mu                 sync.Mutex
	at, calls          int
	points             []string
	corruptRows        bool
	commitDelay        time.Duration
	execFailure        func(string) error
	queryFailure       func(string) error
	transactionFailure func(string) error
}

func (f *storageFault) hit(point string) error {
	if f.transactionFailure != nil {
		if err := f.transactionFailure(point); err != nil {
			return err
		}
	}
	if point == "commit" && f.commitDelay > 0 {
		time.Sleep(f.commitDelay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.corruptRows && point != "row read" {
		return nil
	}
	f.calls++
	f.points = append(f.points, point)
	if f.calls == f.at {
		return errInjectedStorage
	}
	return nil
}

type faultConnector struct {
	driver driver.Driver
	dsn    string
	fault  *storageFault
}

func (c faultConnector) Driver() driver.Driver { return c.driver }
func (c faultConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &faultConnection{Conn: conn, fault: c.fault}, nil
}

type faultConnection struct {
	driver.Conn
	fault *storageFault
}

func (c *faultConnection) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *faultConnection) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if err := c.fault.hit("begin"); err != nil {
		return nil, err
	}
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &faultTransaction{Tx: tx, fault: c.fault}, nil
}
func (c *faultConnection) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.fault.execFailure != nil {
		if err := c.fault.execFailure(query); err != nil {
			return nil, err
		}
	}
	if err := c.fault.hit("exec"); err != nil {
		return nil, err
	}
	result, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	return faultResult{Result: result, fault: c.fault}, nil
}
func (c *faultConnection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.fault.queryFailure != nil {
		if err := c.fault.queryFailure(query); err != nil {
			return nil, err
		}
	}
	if err := c.fault.hit("query"); err != nil {
		return nil, err
	}
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	return &faultRows{Rows: rows, fault: c.fault}, nil
}

type faultTransaction struct {
	driver.Tx
	fault *storageFault
}

func (t *faultTransaction) Commit() error {
	if err := t.fault.hit("commit"); err != nil {
		// A pre-commit driver failure must release its transaction; database/sql
		// considers Commit terminal and will not call driver.Rollback afterward.
		_ = t.Tx.Rollback()
		return err
	}
	return t.Tx.Commit()
}

type faultResult struct {
	driver.Result
	fault *storageFault
}

func (r faultResult) RowsAffected() (int64, error) {
	if err := r.fault.hit("affected rows"); err != nil {
		return 0, err
	}
	return r.Result.RowsAffected()
}
func (r faultResult) LastInsertId() (int64, error) {
	if err := r.fault.hit("insert ID"); err != nil {
		return 0, err
	}
	return r.Result.LastInsertId()
}

type faultRows struct {
	driver.Rows
	fault *storageFault
}

func (r *faultRows) ColumnTypeDatabaseTypeName(index int) string {
	if metadata, ok := r.Rows.(driver.RowsColumnTypeDatabaseTypeName); ok {
		return metadata.ColumnTypeDatabaseTypeName(index)
	}
	return ""
}

func (r *faultRows) Next(values []driver.Value) error {
	if err := r.fault.hit("row read"); err != nil {
		if !r.fault.corruptRows {
			return err
		}
		if nextErr := r.Rows.Next(values); nextErr != nil {
			return err
		}
		// A driver can return a value that cannot be decoded into the schema.
		// Exercise Scan failures separately from transport/iteration failures.
		values[0] = struct{}{}
		return nil
	}
	return r.Rows.Next(values)
}

func (r *faultRows) Close() error {
	err := r.Rows.Close()
	if fault := r.fault.hit("row close"); fault != nil {
		return fault
	}
	return err
}

type atomicFixture struct {
	db      *Store
	actor   Actor
	job     Job
	host    Host
	target  NotificationTarget
	other   Account
	account Account
}

func newAtomicFixture(t *testing.T) atomicFixture {
	t.Helper()
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "data", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	u, err := db.InitAdmin(ctx, "admin", "original-admin-hash")
	if err != nil {
		t.Fatal(err)
	}
	a := actorFor(t, db, u, "session")
	other, err := db.CreateUser(ctx, a, "other", "original-other-hash")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.CreateCredential(ctx, a, Credential{ID: "credential", Name: "Fixture key", PublicKey: "ssh-ed25519 fixture", Fingerprint: "SHA256:fixture", Algorithm: "ssh-ed25519"}, []byte("encrypted-key"))
	if err != nil {
		t.Fatal(err)
	}
	host, err := db.SaveHost(ctx, a, Host{ID: "host", Name: "Fixture host", Address: "127.0.0.1", Port: 22, Username: "fixture", Tags: []string{"ops", "fixture"}}, []byte("encrypted-password"), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	target, err := db.SaveNotificationTarget(ctx, a, NotificationTarget{ID: "hook", Type: "webhook", Name: "Fixture hook", Method: "POST", ContentType: "text/plain", Body: "$job", Enabled: true, Endpoint: &NotificationEndpoint{URL: "https://example.invalid/hook"}, Secrets: []NotificationSecret{{Name: "token", Ciphertext: []byte("encrypted-token")}}}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	unused := target
	unused.ID, unused.Name = "unused-hook", "Unused hook"
	if _, err := db.SaveNotificationTarget(ctx, a, unused, true, nil); err != nil {
		t.Fatal(err)
	}
	job, err := db.SaveJob(ctx, a, Job{ID: "job", Name: "Fixture job", Script: "echo fixture", HostIDs: []string{host.ID}, ExecutionMode: "sequential", NotificationTargetIDs: []string{target.ID}}, []JobSecret{{Name: "TOKEN", Ciphertext: []byte("encrypted-job-token")}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateUserAPIKey(ctx, a, APIKey{ID: "existing-key", UserID: a.ID, Name: "Existing", Purpose: "production", Scopes: []string{ScopeJobsRead}, CreatedAt: 1, ExpiresAt: 2}, "existing-key-hash"); err != nil {
		t.Fatal(err)
	}
	if err := CreateLocalAPIKey(ctx, db, u, APIKey{ID: "existing-local-key", UserID: u.ID, Name: "Fixture local key", Scopes: []string{ScopeJobsRead}, CreatedAt: 1, ExpiresAt: 2}, "existing-local-key-hash"); err != nil {
		t.Fatal(err)
	}
	return atomicFixture{db: db, actor: a, job: job, host: host, target: target, other: other, account: u}
}

func snapshotRows(t *testing.T, db *sql.DB) map[string][]string {
	t.Helper()
	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'")
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	result := map[string][]string{}
	for _, table := range tables {
		result[table] = []string{}
		// Names originate exclusively from this temporary database's migrations.
		rows, err := db.Query(fmt.Sprintf("SELECT * FROM %q", table))
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(values)
			if err != nil {
				t.Fatal(err)
			}
			result[table] = append(result[table], string(encoded))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(result[table])
	}
	return result
}

func TestStorageFailuresPreserveTransactionAtomicity(t *testing.T) {
	ctx := context.Background()
	cases := []atomicCase{
		{"create user", false, func(f atomicFixture) error {
			_, err := f.db.CreateUser(ctx, f.actor, "new-user", "new-hash")
			return err
		}},
		{"change password", false, func(f atomicFixture) error { return f.db.ChangePassword(ctx, f.actor, f.other.ID, "replacement-hash") }},
		{"delete user", false, func(f atomicFixture) error { return f.db.DeleteUser(ctx, f.actor, f.other.ID) }},
		{"settings", false, func(f atomicFixture) error {
			return f.db.SaveUserSettings(ctx, f.actor, UserSettings{AccentColor: "rose", TerminalFont: "courier", TerminalFontSize: 16})
		}},
		{"create credential", false, func(f atomicFixture) error {
			_, err := f.db.CreateCredential(ctx, f.actor, Credential{ID: "new-key", Name: "New key", PublicKey: "public", Algorithm: "ssh-ed25519", Fingerprint: "fingerprint"}, []byte("new-encrypted"))
			return err
		}},
		{"rename credential", false, func(f atomicFixture) error { return f.db.RenameCredential(ctx, f.actor, "credential", "Renamed key") }},
		{"delete credential", false, func(f atomicFixture) error { return f.db.DeleteCredential(ctx, f.actor, "credential") }},
		{"update host", false, func(f atomicFixture) error {
			f.host.Name = "Renamed host"
			_, err := f.db.SaveHost(ctx, f.actor, f.host, []byte("replacement-password"), []byte("replacement-sudo"), false)
			return err
		}},
		{"create host", false, func(f atomicFixture) error {
			f.host.ID = "new-host"
			f.host.Name = "New host"
			_, err := f.db.SaveHost(ctx, f.actor, f.host, []byte("new-password"), nil, true)
			return err
		}},
		{"update job", false, func(f atomicFixture) error {
			f.job.Name = "Renamed job"
			f.job.Script = "echo replacement"
			_, err := f.db.SaveJob(ctx, f.actor, f.job, []JobSecret{{Name: "TOKEN", Ciphertext: []byte("replacement-token")}}, false)
			return err
		}},
		{"delete job", false, func(f atomicFixture) error { return f.db.DeleteJob(ctx, f.actor, f.job.ID, f.job.Version) }},
		{"update notification", false, func(f atomicFixture) error {
			f.target.Name = "Renamed hook"
			_, err := f.db.SaveNotificationTarget(ctx, f.actor, f.target, false, nil)
			return err
		}},
		{"plugin secrets", false, func(f atomicFixture) error {
			_, err := f.db.SavePluginSecrets(ctx, f.actor, "fixture", 0, []PluginSecretChange{{Name: "token", Ciphertext: []byte("encrypted")}}, nil)
			return err
		}},
		{"API key", false, func(f atomicFixture) error {
			return f.db.CreateUserAPIKey(ctx, f.actor, APIKey{ID: "key", UserID: f.actor.ID, Name: "Fixture key", Purpose: "production", Scopes: []string{ScopeJobsRead}, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}, "key-hash")
		}},
		{"list personal keys", true, func(f atomicFixture) error { _, err := f.db.UserAPIKeys(ctx, f.actor); return err }},
		{"resolve personal key", true, func(f atomicFixture) error { _, err := f.db.ResolveAPIKey(ctx, "existing-key-hash", 1); return err }},
		{"revoke personal key", false, func(f atomicFixture) error { return f.db.RevokeUserAPIKey(ctx, f.actor, "existing-key") }},
		{"purge expired keys", false, func(f atomicFixture) error { return f.db.PurgeAPIKeys(ctx, time.Unix(3, 0)) }},
		{"read session", true, func(f atomicFixture) error { _, err := f.db.Session(ctx, "session", time.Now().Unix()); return err }},
		{"read user", true, func(f atomicFixture) error { _, err := f.db.UserByName(ctx, "admin"); return err }},
		{"detect accounts", true, func(f atomicFixture) error { _, err := f.db.HasUsers(ctx); return err }},

		{"create session", false, func(f atomicFixture) error {
			return f.db.CreateSession(ctx, f.account, "new-session", time.Now().Unix(), time.Now().Add(time.Hour).Unix())
		}},
		{"local key", false, func(f atomicFixture) error {
			return CreateLocalAPIKey(ctx, f.db, f.account, APIKey{ID: "new-local-key", UserID: f.actor.ID, Name: "New fixture", Scopes: []string{ScopeJobsRead}, CreatedAt: 1, ExpiresAt: 2}, "new-local-key-hash")
		}},
		{"revoke local key", false, func(f atomicFixture) error { return RevokeLocalAPIKey(ctx, f.db, "existing-local-key") }},
		{"complete hosts page", true, func(f atomicFixture) error { _, err := f.db.HostsPage(ctx, f.actor, ListRequest{}); return err }},
		{"search job hosts", true, func(f atomicFixture) error {
			_, err := f.db.JobsPage(ctx, f.actor, ListRequest{Limit: 1, Query: "fixture"})
			return err
		}},
		{"personal keys page", true, func(f atomicFixture) error {
			_, err := f.db.APIKeysPage(ctx, f.actor, ListRequest{Limit: 1})
			return err
		}},
		{"preserve notification selections", false, func(f atomicFixture) error {
			f.job.Name = "Preserved job"
			f.job.NotificationTargetIDs = nil
			_, err := f.db.SaveJob(ctx, f.actor, f.job, nil, false)
			return err
		}},
		{"reauthenticate current session", true, func(f atomicFixture) error { _, err := f.db.ReauthenticationHash(ctx, f.actor); return err }},
		{"read users", true, func(f atomicFixture) error { _, err := f.db.Users(ctx, f.actor); return err }},
		{"read credentials", true, func(f atomicFixture) error { _, err := f.db.Credentials(ctx, f.actor); return err }},
		{"read hosts", true, func(f atomicFixture) error { _, err := f.db.Hosts(ctx, f.actor); return err }},
		{"read jobs", true, func(f atomicFixture) error { _, err := f.db.Jobs(ctx, f.actor); return err }},
		{"read notifications", true, func(f atomicFixture) error { _, err := f.db.NotificationTargets(ctx, f.actor); return err }},
		{"users page", true, func(f atomicFixture) error {
			_, err := f.db.UsersPage(ctx, f.actor, ListRequest{Limit: 1, Query: "admin"})
			return err
		}},
		{"hosts page", true, func(f atomicFixture) error { _, err := f.db.HostsPage(ctx, f.actor, ListRequest{Limit: 1}); return err }},
		{"jobs page", true, func(f atomicFixture) error { _, err := f.db.JobsPage(ctx, f.actor, ListRequest{Limit: 1}); return err }},
		{"credentials page", true, func(f atomicFixture) error {
			_, err := f.db.CredentialsPage(ctx, f.actor, ListRequest{Limit: 1})
			return err
		}},
		{"notifications page", true, func(f atomicFixture) error {
			_, err := f.db.NotificationsPage(ctx, f.actor, ListRequest{Limit: 1})
			return err
		}},
		{"host key approval", false, func(f atomicFixture) error {
			return f.db.ApproveHostKey(ctx, f.actor, f.host.ID, f.host.Address, f.host.Port, "ssh-ed25519 reviewed-key")
		}},
		{"delete notification", false, func(f atomicFixture) error {
			return f.db.DeleteNotificationTarget(ctx, f.actor, "unused-hook", 1)
		}},
	}
	checkStorageFaultCases(t, newAtomicFixture, cases)
}

func TestStorageBackfillFailuresPreserveSourceRecords(t *testing.T) {
	ctx := context.Background()
	t.Run("list backfill", func(t *testing.T) {
		fixture := func(t *testing.T) atomicFixture {
			f := newAtomicFixture(t)
			if _, err := f.db.db.Exec("DELETE FROM list_state WHERE version = 1"); err != nil {
				t.Fatal(err)
			}
			if _, err := f.db.db.Exec("DELETE FROM list_entries"); err != nil {
				t.Fatal(err)
			}
			return f
		}
		checkStorageFaultCases(t, fixture, []atomicCase{{"rebuild", false, func(f atomicFixture) error { return f.db.initializeLists(ctx) }}})
	})
	t.Run("host membership backfill", func(t *testing.T) {
		fixture := func(t *testing.T) atomicFixture {
			f := newAtomicFixture(t)
			if _, err := f.db.db.Exec("DELETE FROM list_state WHERE version = 2"); err != nil {
				t.Fatal(err)
			}
			if _, err := f.db.db.Exec("DELETE FROM host_tags"); err != nil {
				t.Fatal(err)
			}
			return f
		}
		checkStorageFaultCases(t, fixture, []atomicCase{{"rebuild", false, func(f atomicFixture) error { return f.db.initializeHostTags(ctx) }}})
	})
	t.Run("schema bootstrap", func(t *testing.T) {
		fixture := func(t *testing.T) atomicFixture {
			path := filepath.Join(t.TempDir(), "schema.db")
			file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			dsn := path + "?_pragma=foreign_keys(1)&_txlock=immediate"
			pool, err := sql.Open("sqlite", dsn)
			if err != nil {
				t.Fatal(err)
			}
			pool.SetMaxOpenConns(1)
			db := &Store{db: &database{DB: pool, dialect: "sqlite"}, sqliteDSN: dsn}
			t.Cleanup(func() { db.Close() })
			return atomicFixture{db: db}
		}
		checkStorageFaultCases(t, fixture, []atomicCase{{"migrate", false, func(f atomicFixture) error { return f.db.migrate(ctx) }}})
	})
}

func TestExecutionStorageFailuresPreserveTransactionAtomicity(t *testing.T) {
	ctx := context.Background()
	fixture := func(t *testing.T) atomicFixture {
		f := newAtomicFixture(t)
		_, err := f.db.AdmitRun(ctx, f.actor, RunAdmission{ID: "run", RequestID: "request", JobID: f.job.ID, Version: f.job.Version})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.AppendOutput(ctx, "run", f.host.ID, []byte("original output\n")); err != nil {
			t.Fatal(err)
		}
		if err := f.db.SetRunHost(ctx, "run", f.host.ID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}
		if err := f.db.FinishRun(ctx, "run", "succeeded"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.AdmitRun(ctx, f.actor, RunAdmission{ID: "active", RequestID: "active-request", JobID: f.job.ID, Version: f.job.Version}); err != nil {
			t.Fatal(err)
		}
		_, err = f.db.SavePluginSecrets(ctx, f.actor, "fixture", 0, []PluginSecretChange{{Name: "token", Ciphertext: []byte("original-encrypted")}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	checkStorageFaultCases(t, fixture, []atomicCase{
		{"new admission", false, func(f atomicFixture) error {
			_, err := f.db.AdmitRun(ctx, f.actor, RunAdmission{ID: "new-run", RequestID: "new-request", JobID: f.job.ID, Version: f.job.Version})
			return err
		}},
		{"admission replay", true, func(f atomicFixture) error {
			_, err := f.db.AdmitRun(ctx, f.actor, RunAdmission{ID: "unused", RequestID: "request", JobID: f.job.ID, Version: f.job.Version})
			return err
		}},
		{"output append", false, func(f atomicFixture) error {
			return f.db.AppendOutput(ctx, "active", f.host.ID, []byte("new output\n"))
		}},
		{"host completion", false, func(f atomicFixture) error {
			return f.db.SetRunHost(ctx, "active", f.host.ID, "failed", "Connection failed", nil)
		}},
		{"run completion", false, func(f atomicFixture) error { return f.db.FinishRun(ctx, "active", "failed") }},
		{"startup recovery", false, func(f atomicFixture) error { return f.db.RecoverRuns(ctx) }},
		{"output tail", true, func(f atomicFixture) error {
			_, _, err := f.db.RunOutputTail(ctx, f.actor, "run", f.host.ID)
			return err
		}},
		{"output page", true, func(f atomicFixture) error { _, err := f.db.RunOutput(ctx, f.actor, "run", f.host.ID, 0); return err }},
		{"output history", true, func(f atomicFixture) error {
			_, _, err := f.db.RunOutputBefore(ctx, f.actor, "run", f.host.ID, 999, 0)
			return err
		}},
		{"fail unlaunched run", false, func(f atomicFixture) error { return f.db.FailUnlaunchedRun(ctx, "active") }},
		{"job latest result", true, func(f atomicFixture) error { _, err := f.db.Jobs(ctx, f.actor); return err }},
		{"run detail", true, func(f atomicFixture) error { _, err := f.db.Run(ctx, f.actor, "run"); return err }},
		{"run history", true, func(f atomicFixture) error { _, err := f.db.Runs(ctx, f.actor, f.job.ID); return err }},
		{"run deletion", false, func(f atomicFixture) error { return DeleteCompletedRun(ctx, f.db, f.actor, "run") }},
		{"archive block", false, func(f atomicFixture) error { _, err := f.db.compressOutputBlock(ctx, "run", f.host.ID); return err }},
		{"plugin metadata", true, func(f atomicFixture) error { _, err := f.db.PluginSecretMetadata(ctx, f.actor, "fixture"); return err }},
		{"plugin secret", true, func(f atomicFixture) error { _, err := f.db.PluginSecret(ctx, f.actor, "fixture", "token"); return err }},
		{"plugin connection snapshot", true, func(f atomicFixture) error {
			_, err := f.db.PluginSecretsSnapshot(ctx, f.actor, "fixture", 1)
			return err
		}},
		{"plugin update", false, func(f atomicFixture) error {
			_, err := f.db.SavePluginSecrets(ctx, f.actor, "fixture", 1, []PluginSecretChange{{Name: "token", Ciphertext: []byte("replacement-encrypted")}}, []string{ScopePluginsInvoke, ScopeHostsWrite})
			return err
		}},
	})
}

type atomicCase struct {
	name string
	read bool
	run  func(atomicFixture) error
}

func checkStorageFaultCases(t *testing.T, fixture func(*testing.T) atomicFixture, cases []atomicCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, corrupt := range []bool{false, true} {
				points := []string{}
				for at := 0; at <= len(points); at++ {
					f := fixture(t)
					original := f.db.db.DB
					before := snapshotRows(t, original)
					fault := &storageFault{at: at, corruptRows: corrupt}
					pool := sql.OpenDB(faultConnector{driver: original.Driver(), dsn: f.db.sqliteDSN, fault: fault})
					pool.SetMaxOpenConns(1)
					f.db.db.DB = pool
					err := tc.run(f)
					f.db.db.DB = original
					if closeErr := pool.Close(); closeErr != nil {
						t.Fatal(closeErr)
					}
					after := snapshotRows(t, original)
					if at == 0 {
						if err != nil {
							t.Fatal("positive control failed", err)
						}
						if tc.read != reflect.DeepEqual(before, after) {
							t.Fatal("positive control did not perform the expected read or mutation")
						}
						points = fault.points
						if len(points) == 0 {
							if !corrupt {
								t.Fatal("no storage boundaries exercised")
							}
						}
						f.db.Close()
						continue
					}
					if fault.calls < at {
						t.Fatalf("fault %d/%d was never reached", at, len(points))
					}
					if err == nil {
						t.Fatalf("failure at %s (%d/%d) was reported as success", points[at-1], at, len(points))
					}
					if failure, ok := problem.As(err); ok && failure.Kind() != problem.Unavailable && failure.Kind() != problem.Uncertain {
						t.Fatalf("storage failure at %s (%d/%d) was misreported as a client or authority error: %v", points[at-1], at, len(points), err)
					}
					if !reflect.DeepEqual(before, after) {
						t.Fatalf("failure at %s (%d/%d) partially changed persisted data", points[at-1], at, len(points))
					}
					f.db.Close()
				}
			}
		})
	}
}

func TestVaultInitializationFailuresPreserveRecords(t *testing.T) {
	ctx := context.Background()
	vault, err := secrets.New(bytes.Repeat([]byte{17}, 32))
	if err != nil {
		t.Fatal(err)
	}
	fixture := func(t *testing.T) atomicFixture {
		db, err := Open(ctx, filepath.Join(t.TempDir(), "data", "piped.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return atomicFixture{db: db}
	}
	checkStorageFaultCases(t, fixture, []atomicCase{{"pin key", false, func(f atomicFixture) error { return f.db.VerifyVault(ctx, vault) }}})
	checked := func(t *testing.T) atomicFixture {
		f := fixture(t)
		if err := f.db.VerifyVault(ctx, vault); err != nil {
			t.Fatal(err)
		}
		return f
	}
	checkStorageFaultCases(t, checked, []atomicCase{{"verify pinned key", true, func(f atomicFixture) error { return f.db.VerifyVault(ctx, vault) }}})
}

func TestRelatedResourceFailuresPreserveTransactionAtomicity(t *testing.T) {
	ctx := context.Background()
	fixture := func(t *testing.T) atomicFixture {
		f := newAtomicFixture(t)
		_, err := f.db.SaveHost(ctx, f.actor, Host{ID: "tagged-host", Name: "Tagged host", Address: "127.0.0.2", Port: 22, Username: "fixture", Tags: []string{"ops"}, CredentialID: "credential"}, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		f.job.HostTags = []string{"ops"}
		f.job.ExcludedHostIDs = []string{"tagged-host"}
		f.job.Schedule = &JobSchedule{Cron: "* * * * *", Enabled: true}
		f.job, err = f.db.SaveJob(ctx, f.actor, f.job, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	checkStorageFaultCases(t, fixture, []atomicCase{
		{"rename referenced credential", false, func(f atomicFixture) error {
			return f.db.RenameCredential(ctx, f.actor, "credential", "Changed credential")
		}},
		{"delete tagged host", false, func(f atomicFixture) error { return f.db.DeleteHost(ctx, f.actor, "tagged-host", 1) }},
		{"update target selections", false, func(f atomicFixture) error {
			f.job.Name = "Changed job"
			_, err := f.db.SaveJob(ctx, f.actor, f.job, nil, false)
			return err
		}},
		{"copy job", false, func(f atomicFixture) error {
			copied := f.job
			copied.ID = "copied-job"
			copied.Name = "Copied job"
			_, err := f.db.CopyJob(ctx, f.actor, copied, nil, JobCopy{ID: f.job.ID, Version: f.job.Version}, func(values []JobSecret) ([]JobSecret, error) {
				return []JobSecret{{Name: "TOKEN", Ciphertext: []byte("new-ciphertext")}}, nil
			})
			return err
		}},
		{"scheduled jobs", true, func(f atomicFixture) error { _, err := f.db.ScheduledJobs(ctx); return err }},
		{"scheduled admission", false, func(f atomicFixture) error {
			// Every fixture activates its schedule at creation time. Choose a due
			// minute after this fixture, not before the entire fault matrix runs.
			minute := time.Now().Add(2 * time.Minute).Truncate(time.Minute)
			_, err := f.db.CreateScheduledRun(ctx, "scheduled", f.job.ID, f.job.Version, minute.Unix(), func() time.Time { return minute })
			return err
		}},
	})
}

func TestAdministratorBootstrapFailuresPreserveEmptyDatabase(t *testing.T) {
	ctx := context.Background()
	fixture := func(t *testing.T) atomicFixture {
		db, err := Open(ctx, filepath.Join(t.TempDir(), "data", "piped.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return atomicFixture{db: db}
	}
	checkStorageFaultCases(t, fixture, []atomicCase{{"initialize administrator", false, func(f atomicFixture) error { _, err := f.db.InitAdmin(ctx, "admin", "fixture-hash"); return err }}})
}

func TestExecutionGenerationFailuresPreserveDurableOwnership(t *testing.T) {
	ctx := context.Background()
	var owner *ExecutionOwner
	fixture := func(t *testing.T) atomicFixture {
		f := newAtomicFixture(t)
		var err error
		owner, err = f.db.AcquireExecutionOwner(ctx)
		if err != nil {
			t.Fatal(err)
		}
		acquired := owner
		t.Cleanup(func() { acquired.Close() })
		if _, err := f.db.db.ExecContext(ctx, "UPDATE execution_ownership SET token = 'previous-generation' WHERE id = 1"); err != nil {
			t.Fatal(err)
		}
		return f
	}
	checkStorageFaultCases(t, fixture, []atomicCase{{"claim generation", false, func(atomicFixture) error { _, err := owner.Claim(ctx); return err }}})
	stoppedFixture := func(t *testing.T) atomicFixture {
		f := fixture(t)
		if _, err := owner.Claim(ctx); err != nil {
			t.Fatal(err)
		}
		return f
	}
	checkStorageFaultCases(t, stoppedFixture, []atomicCase{{"acknowledge joined workers", false, func(atomicFixture) error { return owner.MarkStopped(ctx) }}})
}

func TestAPIKeyAuthorityStorageFailuresCannotAuthorizeOperation(t *testing.T) {
	ctx := context.Background()
	fixture := func(t *testing.T) atomicFixture {
		f := newAtomicFixture(t)
		key := APIKey{ID: "current-key", UserID: f.actor.ID, Name: "Current", Purpose: "production", Scopes: []string{ScopeJobsRead}, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}
		if err := f.db.CreateUserAPIKey(ctx, f.actor, key, "current-key-hash"); err != nil {
			t.Fatal(err)
		}
		actor, err := f.db.ResolveAPIKey(ctx, "current-key-hash", time.Now().Unix())
		if err != nil {
			t.Fatal(err)
		}
		f.actor = actor
		return f
	}
	checkStorageFaultCases(t, fixture, []atomicCase{{"authorize API key", true, func(f atomicFixture) error { return f.db.Authorize(ctx, f.actor, ScopeJobsRead) }}})
}

func TestFailedOverlapWatermarkCommitCannotConsumeOccurrence(t *testing.T) {
	ctx := context.Background()
	f := newAtomicFixture(t)
	at := time.Now().Add(time.Hour).Truncate(time.Minute)
	var err error
	f.job.Schedule = &JobSchedule{Cron: "* * * * *", Enabled: true}
	f.job, err = f.db.SaveJob(ctx, f.actor, f.job, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.AdmitRun(ctx, f.actor, RunAdmission{ID: "active", RequestID: "active", JobID: f.job.ID, Version: f.job.Version}); err != nil {
		t.Fatal(err)
	}
	before := snapshotRows(t, f.db.db.DB)
	original := f.db.db.DB
	fault := &storageFault{}
	pool := sql.OpenDB(faultConnector{driver: original.Driver(), dsn: f.db.sqliteDSN, fault: fault})
	defer pool.Close()
	f.db.db.DB = pool
	_, err = f.db.CreateScheduledRun(ctx, "overlap", f.job.ID, f.job.Version, at.Unix(), func() time.Time { return at })
	f.db.db.DB = original
	if !errors.Is(err, ErrScheduleSkipped) {
		t.Fatal("overlap positive control failed", err)
	}
	commit := slices.Index(fault.points, "commit") + 1
	if commit == 0 {
		t.Fatal("overlap did not durably consume successful skip")
	}
	if _, err := original.Exec("UPDATE jobs SET last_schedule_minute = ? WHERE id = ?", 0, f.job.ID); err != nil {
		t.Fatal(err)
	}
	fault.at = commit
	fault.calls = 0
	fault.points = nil
	f.db.db.DB = pool
	_, err = f.db.CreateScheduledRun(ctx, "overlap", f.job.ID, f.job.Version, at.Unix(), func() time.Time { return at })
	f.db.db.DB = original
	if !errors.Is(err, errInjectedStorage) {
		t.Fatal("failed overlap commit misreported as successful skip", err)
	}
	if !reflect.DeepEqual(before, snapshotRows(t, original)) {
		t.Fatal("failed overlap commit consumed occurrence")
	}
}
