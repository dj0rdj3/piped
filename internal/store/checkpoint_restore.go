package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"slices"
	"strings"

	"piped/internal/lifecycle"
)

// RestoreUpdateSnapshot is restricted to the private, still-active update
// authority. It rebuilds only tables named by embedded migrations and replays
// their original checked prefix. Manual recovery remains a separate operation.
func RestoreUpdateSnapshot(ctx context.Context, settings Config, input io.ReadSeeker) error {
	header, err := readCheckpointSnapshot(ctx, input, nil)
	if err != nil {
		return err
	}
	dialect := settings.Driver
	if dialect == "" {
		dialect = "sqlite"
	}
	if header.Database.Driver != dialect {
		return errors.New("update checkpoint belongs to a different database family")
	}
	storage, err := openCheckpointStore(ctx, settings)
	if err != nil {
		return err
	}
	defer storage.Close()
	return storage.restoreUpdateSnapshot(ctx, input, header)
}

func (storage *Store) restoreUpdateSnapshot(ctx context.Context, input io.ReadSeeker, header checkpointSnapshotHeader) error {
	dialect := storage.db.dialect
	return storage.checkpointConnection(ctx, func(conn *sql.Conn) error {
		if err := storage.db.requireUpdateGuard(ctx, conn); err != nil {
			return err
		}
		tables, err := storage.checkpointTables(ctx, conn, migrations)
		if err != nil {
			return err
		}
		if err := storage.checkpointDependencies(ctx, conn, tables); err != nil {
			return err
		}
		if dialect == "mysql" || dialect == "mariadb" {
			// Only this disposable physical session changes FK checking. Re-enable
			// before creating/importing rows so restored constraints are enforced.
			if _, err := conn.ExecContext(ctx, "SET SESSION foreign_key_checks = 0"); err != nil {
				return err
			}
			if err := storage.dropCheckpointTables(ctx, conn); err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, "SET SESSION foreign_key_checks = 1"); err != nil {
				return err
			}
			return storage.rebuildCheckpoint(ctx, conn, conn, input, header)
		}
		if dialect == "sqlite" {
			// DROP TABLE performs implicit deletes when SQLite FK checks are on.
			// Validate every restored reference before committing the transaction.
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
				return err
			}
			defer func() {
				cleanup, cancel := context.WithTimeout(context.Background(), lifecycle.StorageTimeout)
				defer cancel()
				if _, err := conn.ExecContext(cleanup, "PRAGMA foreign_keys = ON"); err != nil {
					_ = conn.Raw(func(any) error { return driver.ErrBadConn })
				}
			}()
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := storage.dropCheckpointTables(ctx, tx); err != nil {
			return err
		}
		if err := storage.rebuildCheckpoint(ctx, tx, conn, input, header); err != nil {
			return err
		}
		return tx.Commit()
	})
}

func (s *Store) dropCheckpointTables(ctx context.Context, conn migrationConnection) error {
	tables, err := s.checkpointTables(ctx, conn, migrations)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(tables))
	for _, table := range tables {
		names = append(names, s.checkpointQuote(table.name))
	}
	if len(names) == 0 {
		return nil // An interrupted MySQL restore may already have dropped them.
	}
	if s.db.dialect == "postgres" {
		// No CASCADE: dependencies outside Piped's tables abort the transaction.
		_, err := conn.ExecContext(ctx, "DROP TABLE "+strings.Join(names, ","))
		return err
	}
	for _, name := range slices.Backward(names) {
		if _, err := conn.ExecContext(ctx, "DROP TABLE "+name); err != nil {
			return err
		}
	}
	return nil
}

type checkpointMigrationConnection struct{ migrationConnection }

func (conn checkpointMigrationConnection) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.HasPrefix(strings.TrimSpace(query), "CREATE TABLE update_guard (") {
		return driver.RowsAffected(0), nil
	}
	return conn.migrationConnection.ExecContext(ctx, query, args...)
}

func (s *Store) rebuildCheckpoint(ctx context.Context, target migrationConnection, physical *sql.Conn, input io.ReadSeeker, header checkpointSnapshotHeader) error {
	definitions := checkpointMigrationFiles{FS: migrations, directory: migrationDirectory(s.db.dialect), count: len(header.Database.Migrations)}
	if err := s.applyMigrationFiles(ctx, checkpointMigrationConnection{target}, definitions); err != nil {
		return err
	}
	tables, err := s.checkpointTables(ctx, target, definitions)
	if err != nil {
		return err
	}
	expected := make(map[string]snapshotTable, len(tables))
	for _, table := range tables {
		expected[table.name] = table
	}
	if len(tables) != len(header.Tables) {
		return errors.New("update checkpoint does not contain its complete original schema")
	}
	for _, table := range header.Tables {
		if expected[table.Name].columns != strings.Join(table.Columns, ",") {
			return errors.New("update checkpoint columns differ from its original schema")
		}
	}
	sequences, err := s.checkpointSequences(ctx, target, tables)
	if err != nil {
		return err
	}
	if len(sequences) != len(header.Sequences) {
		return errors.New("update checkpoint does not contain its original identity sequences")
	}
	for _, sequence := range sequences {
		if !slices.ContainsFunc(header.Sequences, func(original checkpointSequence) bool {
			return original.Table == sequence.Table && original.Column == sequence.Column
		}) {
			return errors.New("update checkpoint identity differs from its original schema")
		}
	}
	dataTarget := target
	var dataTransaction *sql.Tx
	if s.db.dialect == "mysql" || s.db.dialect == "mariadb" {
		// DDL commits implicitly, but importing history must not fsync once per
		// row. Keep all row changes in one transaction on the locked session.
		dataTransaction, err = physical.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer dataTransaction.Rollback()
		dataTarget = dataTransaction
	}
	for _, table := range slices.Backward(tables) {
		if table.name != "schema_migrations" {
			if _, err := dataTarget.ExecContext(ctx, "DELETE FROM "+s.checkpointQuote(table.name)); err != nil {
				return err
			}
		}
	}
	_, err = readCheckpointSnapshot(ctx, input, func(row checkpointRow) error {
		if row.table.name == "schema_migrations" {
			return nil // Recreated from the verified migration prefix above.
		}
		table := expected[row.table.name]
		columns := strings.Split(table.columns, ",")
		for index, column := range columns {
			columns[index] = s.checkpointQuote(column)
		}
		override := ""
		if s.db.dialect == "postgres" {
			override = " OVERRIDING SYSTEM VALUE"
		}
		query := "INSERT INTO " + s.checkpointQuote(table.name) + "(" + strings.Join(columns, ",") + ")" + override + " VALUES (" + placeholders(len(row.values)) + ")"
		_, err := dataTarget.ExecContext(ctx, s.db.query(query), row.values...)
		return err
	})
	if err != nil {
		return err
	}
	if dataTransaction != nil {
		if err := dataTransaction.Commit(); err != nil {
			return err
		}
	}
	// MySQL's identity ALTER statements follow the data commit; they must not
	// implicitly commit a partially imported row stream.
	if err := s.restoreCheckpointSequences(ctx, target, header); err != nil {
		return err
	}
	if s.db.dialect == "sqlite" {
		rows, err := target.QueryContext(ctx, "PRAGMA foreign_key_check")
		if err != nil {
			return err
		}
		invalid := rows.Next()
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if invalid {
			return errors.New("update checkpoint violates database references")
		}
	}
	return nil
}
