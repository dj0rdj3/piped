package store

import (
	"context"
	"encoding/hex"
	"errors"
)

var ErrRestoreDestination = errors.New("restore requires an empty database or its own committed recovery transaction")

// OpenRestoreDatabase checks the destination under the migration session lock,
// before any DDL. Reconciliation may reopen only the exact committed operation.
func OpenRestoreDatabase(ctx context.Context, settings Config, operation string) (*Store, error) {
	decoded, err := hex.DecodeString(operation)
	if err != nil || len(decoded) != 32 {
		return nil, errors.New("invalid restore operation identity")
	}
	return openDatabase(ctx, settings, operation)
}

func (s *Store) checkRestoreDestination(ctx context.Context, conn migrationConnection) error {
	query := "SELECT table_name, table_type FROM information_schema.tables WHERE table_schema = DATABASE()"
	if s.db.dialect == "postgres" {
		query = "SELECT table_name, table_type FROM information_schema.tables WHERE table_schema = current_schema()"
	}
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	metadata := map[string]bool{"schema_migrations": true, "store_lock": true, "execution_ownership": true, "list_state": true}
	known := map[string]bool{"schema_migrations": true, "store_lock": true, "execution_ownership": true, "list_state": true, "sessions": true, "restore_state": true, "update_guard": true}
	for _, table := range snapshotTables {
		known[table.name] = true
	}
	var tables []string
	hasRestoreState := false
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return errors.Join(err, rows.Close())
		}
		if !known[name] || kind != "BASE TABLE" {
			return errors.Join(ErrRestoreDestination, rows.Close())
		}
		tables = append(tables, name)
		hasRestoreState = hasRestoreState || name == "restore_state"
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if hasRestoreState {
		operation, err := restoredSnapshot(ctx, conn)
		if err != nil {
			return err
		}
		if operation != "" {
			if operation == s.restoreOperation {
				return nil
			}
			return ErrRestoreDestination
		}
	}
	for _, name := range tables {
		if metadata[name] {
			continue
		}
		// Identifiers must be exact members of the host-defined catalog above.
		rows, err := conn.QueryContext(ctx, "SELECT 1 FROM "+name+" LIMIT 1")
		if err != nil {
			return err
		}
		populated := rows.Next()
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if populated {
			return ErrRestoreDestination
		}
	}
	return nil
}

func restoredSnapshot(ctx context.Context, conn migrationConnection) (string, error) {
	rows, err := conn.QueryContext(ctx, "SELECT snapshot_id FROM restore_state WHERE id = 1")
	if err != nil {
		return "", err
	}
	var operation string
	if rows.Next() {
		if err := rows.Scan(&operation); err != nil {
			return "", errors.Join(err, rows.Close())
		}
	}
	return operation, errors.Join(rows.Err(), rows.Close())
}
