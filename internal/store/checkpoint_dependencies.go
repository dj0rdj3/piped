package store

import (
	"context"
	"errors"
	"slices"
)

// An application rollback must never cascade into an operator-owned table.
// Inspect references before backup and again before DDL, including references
// created by another database client after the checkpoint was written.
func (s *Store) checkpointDependencies(ctx context.Context, conn migrationConnection, tables []snapshotTable) error {
	query := `SELECT m.name, f."table", '' FROM sqlite_schema m JOIN pragma_foreign_key_list(m.name) f WHERE m.type = 'table'`
	if s.db.dialect == "postgres" {
		query = `SELECT source.relname, destination.relname, CASE WHEN source_namespace.nspname = current_schema() THEN '' ELSE source_namespace.nspname END
FROM pg_constraint constraint_entry
JOIN pg_class source ON source.oid = constraint_entry.conrelid
JOIN pg_namespace source_namespace ON source_namespace.oid = source.relnamespace
JOIN pg_class destination ON destination.oid = constraint_entry.confrelid
JOIN pg_namespace destination_namespace ON destination_namespace.oid = destination.relnamespace
WHERE constraint_entry.contype = 'f' AND destination_namespace.nspname = current_schema()`
	} else if s.db.dialect != "sqlite" {
		query = `SELECT table_name, referenced_table_name, CASE WHEN table_schema = DATABASE() THEN '' ELSE table_schema END FROM information_schema.key_column_usage WHERE referenced_table_schema = DATABASE()`
	}
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	for rows.Next() {
		var source, destination, outsideSchema string
		if err := rows.Scan(&source, &destination, &outsideSchema); err != nil {
			return errors.Join(err, rows.Close())
		}
		ownedSource := slices.ContainsFunc(tables, func(table snapshotTable) bool { return table.name == source }) && outsideSchema == ""
		ownedDestination := slices.ContainsFunc(tables, func(table snapshotTable) bool { return table.name == destination })
		if ownedDestination && !ownedSource {
			return errors.Join(errors.New("update checkpoint cannot replace application tables referenced by unrelated tables"), rows.Close())
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}
