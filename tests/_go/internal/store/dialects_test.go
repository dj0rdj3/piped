package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgresBindingPreservesQuotedQuestionMarks(t *testing.T) {
	for _, test := range []struct{ query, want string }{
		{`SELECT ?`, `SELECT $1`},
		{`SELECT '?', "?", ?, 'it''s ?' WHERE id = ?`, `SELECT '?', "?", $1, 'it''s ?' WHERE id = $2`},
		{`SELECT "a""?", '', ?, '??', ?`, `SELECT "a""?", '', $1, '??', $2`},
		{`SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?`, `SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10`},
	} {
		t.Run(test.query, func(t *testing.T) {
			if got := bindPostgres(test.query); got != test.want {
				t.Fatalf("binding changed SQL literals or parameter order: %q", got)
			}
		})
	}
}

func TestDatabaseAdaptersPreserveVendorQuerySemantics(t *testing.T) {
	query := `SELECT run_source, run_sequence FROM runs WHERE name = ?`
	for _, test := range []struct {
		driver, want, contains string
		reclaim                bool
	}{
		{"sqlite", `SELECT trigger, rowid FROM runs WHERE name = ?`, `instr(name, ?) > 0`, false},
		{"postgres", `SELECT run_source, run_sequence FROM runs WHERE name = $1`, `strpos(name, ?) > 0`, true},
		{"mysql", query, `LOCATE(?, name) > 0`, false},
		{"mariadb", query, `LOCATE(?, name) > 0`, true},
	} {
		t.Run(test.driver, func(t *testing.T) {
			adapter := adapterFor(test.driver)
			if adapter == nil || adapter.bind(query) != test.want || adapter.contains("name") != test.contains {
				t.Fatal("vendor query adaptation changed")
			}
			s := &Store{db: &database{dialect: test.driver}}
			if s.SupportsServerReclamation() != test.reclaim {
				t.Fatal("unsupported reclamation capability advertised")
			}
		})
	}
	if adapterFor("unsupported") != nil {
		t.Fatal("unknown database driver accepted")
	}
	args := []any{true, false, "?", int64(7), nil}
	if got := sqlArguments(args); !reflect.DeepEqual(got, []any{int64(1), int64(0), "?", int64(7), nil}) {
		t.Fatalf("SQL values changed: %#v", got)
	}
}

func TestConstraintClassificationPreservesUnrelatedErrors(t *testing.T) {
	for _, test := range []struct {
		name            string
		err             error
		unique, foreign bool
	}{
		{"nil", nil, false, false},
		{"unrelated", errors.New("connection unavailable"), false, false},
		{"mysql unique", &mysql.MySQLError{Number: 1062}, true, false},
		{"mysql referenced", &mysql.MySQLError{Number: 1451}, false, true},
		{"mysql missing parent", &mysql.MySQLError{Number: 1452}, false, true},
		{"mysql other", &mysql.MySQLError{Number: 1045}, false, false},
		{"postgres unique", &pgconn.PgError{Code: "23505"}, true, false},
		{"postgres reference", &pgconn.PgError{Code: "23503"}, false, true},
		{"postgres restrict", &pgconn.PgError{Code: "23001"}, false, true},
		{"postgres other", &pgconn.PgError{Code: "08006"}, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := test.err
			if err != nil {
				err = fmt.Errorf("operation failed: %w", err)
			}
			if uniqueViolation(err) != test.unique || foreignKeyViolation(err) != test.foreign {
				t.Fatal("constraint error misclassified")
			}
		})
	}
}

func TestQueryStringsRejectsQueryAndScanErrors(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	for _, query := range []string{`SELECT missing_column FROM users`, `SELECT NULL`} {
		t.Run(query, func(t *testing.T) {
			tx, err := db.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.queryStrings(ctx, query); err == nil {
				t.Fatal("invalid query or NULL result was accepted")
			}
			// A query error aborts a PostgreSQL transaction; a client scan error
			// must still close its rows and leave that transaction usable.
			if query == `SELECT NULL` {
				values, err := tx.queryStrings(ctx, `SELECT ? AS label UNION ALL SELECT ? ORDER BY label`, "second", "first")
				if err != nil || !reflect.DeepEqual(values, []string{"first", "second"}) {
					t.Fatalf("result order changed or prior scan failure leaked rows: %v %v", values, err)
				}
			}
		})
	}
}
