package store

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"piped/tests/testdatabase"
)

func TestLogicalSnapshotRejectsTrailingJSONAndUnboundedOrFailedInput(t *testing.T) {
	for _, scenario := range []string{"trailing", "oversized-row", "reader-failure"} {
		t.Run(scenario, func(t *testing.T) {
			db := openTest(t)
			record := snapshotRecord{Table: "list_state", Values: []snapshotValue{{Type: "integer", Text: "123"}}}
			encoded, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			var input io.Reader = bytes.NewReader(append(encoded, []byte(" {}")...))
			if scenario == "oversized-row" {
				input = strings.NewReader(strings.Repeat(" ", 4*1024*1024) + string(encoded))
			}
			if scenario == "reader-failure" {
				input = io.MultiReader(bytes.NewReader(append(encoded, '\n')), failedSnapshotReader{})
			}
			if err := db.ImportSnapshot(context.Background(), input, strings.Repeat("a", 64), nil); err == nil {
				t.Fatal("invalid snapshot stream accepted", scenario)
			}
			if initialized, err := db.HasUsers(context.Background()); err != nil || initialized {
				t.Fatal("failed import changed destination", err)
			}
			if marker, err := db.RestoredSnapshot(context.Background()); err != nil || marker != "" {
				t.Fatal("failed import recorded success", err)
			}
		})
	}
	db := openTest(t)
	rows, err := db.db.QueryContext(context.Background(), "SELECT id FROM users")
	if err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if err := exportSnapshotRows(json.NewEncoder(io.Discard), rows); err == nil {
		t.Fatal("closed snapshot cursor accepted")
	}
}

type failedSnapshotReader struct{}

func (failedSnapshotReader) Read([]byte) (int, error) { return 0, errInjectedStorage }

type failedSnapshotRowWriter struct {
	bytes.Buffer
	rejected bool
}

func (output *failedSnapshotRowWriter) Write(data []byte) (int, error) {
	var record map[string]json.RawMessage
	if err := json.Unmarshal(data, &record); err != nil {
		return 0, err
	}
	if _, ok := record["values"]; ok {
		output.rejected = true
		return 0, failureSnapshotWrite
	}
	return output.Buffer.Write(data)
}

func TestSnapshotExportRowWriteFailureDoesNotPublishOrChangeSource(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	account, err := db.InitAdmin(ctx, "row-write-admin", "retained password hash")
	if err != nil {
		t.Fatal(err)
	}
	output := &failedSnapshotRowWriter{}
	filesIncluded := false
	err = db.ExportSnapshot(ctx, output, func() error { filesIncluded = true; return nil })
	if !errors.Is(err, failureSnapshotWrite) || !output.rejected || filesIncluded || output.Len() == 0 {
		t.Fatal("row write failure was hidden or publication continued", err, output.rejected, filesIncluded, output.Len())
	}
	unchanged, err := db.UserByName(ctx, "row-write-admin")
	if err != nil || unchanged.ID != account.ID || unchanged.PasswordHash != "retained password hash" {
		t.Fatal("failed export changed source", err)
	}
	var retry bytes.Buffer
	if err := db.ExportSnapshot(ctx, &retry, nil); err != nil || !bytes.Contains(retry.Bytes(), []byte("row-write-admin")) {
		t.Fatal("export could not retry after write failure", err)
	}
}

type sequenceFailureConnector struct {
	driver driver.Driver
	dsn    string
	hit    *bool
}

func (connector sequenceFailureConnector) Driver() driver.Driver { return connector.driver }
func (connector sequenceFailureConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := connector.driver.Open(connector.dsn)
	if err != nil {
		return nil, err
	}
	return &sequenceFailureConnection{Conn: conn, hit: connector.hit}, nil
}

type sequenceFailureConnection struct {
	driver.Conn
	hit *bool
}

func (conn *sequenceFailureConnection) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	return conn.Conn.(driver.ConnBeginTx).BeginTx(ctx, options)
}
func (conn *sequenceFailureConnection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return conn.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}
func (conn *sequenceFailureConnection) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "setval(") {
		*conn.hit = true
		return nil, errInjectedStorage
	}
	return conn.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}
func TestPostgresIdentitySequenceFailureRollsBackRowsAndCanBeRetried(t *testing.T) {
	driver, dsn := testdatabase.Settings(t)
	if driver != "postgres" {
		t.Skip("PostgreSQL identity sequence contract")
	}
	source := openTest(t)
	if _, err := source.InitAdmin(context.Background(), "restored-admin", "preserved hash"); err != nil {
		t.Fatal(err)
	}
	var snapshot bytes.Buffer
	if err := source.ExportSnapshot(context.Background(), &snapshot, nil); err != nil {
		t.Fatal(err)
	}
	target, err := OpenDatabase(context.Background(), Config{Driver: driver, DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	original := target.db.DB
	hit := false
	pool := sql.OpenDB(sequenceFailureConnector{driver: original.Driver(), dsn: dsn, hit: &hit})
	pool.SetMaxOpenConns(4)
	target.db.DB = pool
	result := target.ImportSnapshot(context.Background(), bytes.NewReader(snapshot.Bytes()), strings.Repeat("a", 64), nil)
	target.db.DB = original
	pool.Close()
	if !hit || !errors.Is(result, errInjectedStorage) {
		t.Fatal("identity sequence failure ignored or never reached", hit, result)
	}
	if initialized, err := target.HasUsers(context.Background()); err != nil || initialized {
		t.Fatal("failed sequence update committed account", err)
	}
	if err := target.ImportSnapshot(context.Background(), bytes.NewReader(snapshot.Bytes()), strings.Repeat("a", 64), nil); err != nil {
		t.Fatal("restore could not retry after sequence failure", err)
	}
	account, err := target.UserByName(context.Background(), "restored-admin")
	if err != nil || account.PasswordHash != "preserved hash" {
		t.Fatal("retry lost account", err)
	}
}

// Cancellation can close a SQL cursor after Next succeeds and before Scan.
// Forward through actual database/sql errors, rather than inventing row values.
type closingSnapshotCursor struct {
	*sql.Rows
	reached bool
}

func (cursor *closingSnapshotCursor) Scan(values ...any) error {
	cursor.reached = true
	if err := cursor.Rows.Close(); err != nil {
		return err
	}
	return cursor.Rows.Scan(values...)
}
func TestSnapshotExportRejectsCursorClosureBeforeDecoding(t *testing.T) {
	db := openTest(t)
	account, err := db.InitAdmin(context.Background(), "source-admin", "preserved hash")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.db.QueryContext(context.Background(), "SELECT id FROM users")
	if err != nil {
		t.Fatal(err)
	}
	cursor := &closingSnapshotCursor{Rows: rows}
	var output bytes.Buffer
	if err := exportSnapshotRows(json.NewEncoder(&output), cursor); err == nil || !cursor.reached || output.Len() != 0 {
		t.Fatal("closed cursor produced a snapshot row", cursor.reached, output.Len(), err)
	}
	unchanged, err := db.UserByName(context.Background(), "source-admin")
	if err != nil || unchanged.ID != account.ID || unchanged.PasswordHash != account.PasswordHash {
		t.Fatal("failed export changed source account", err)
	}
}

func TestSnapshotImportRefusesAnActiveController(t *testing.T) {
	db := openTest(t)
	owner, err := db.AcquireExecutionOwner(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := db.ImportSnapshot(context.Background(), strings.NewReader(""), strings.Repeat("a", 64), nil); !errors.Is(err, ErrExecutionOwned) {
		t.Fatal("restore bypassed active execution ownership", err)
	}
	if initialized, err := db.HasUsers(context.Background()); err != nil || initialized {
		t.Fatal("refused import changed target", err)
	}
}
