package store

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
)

type checkpointSequence struct {
	Table  string `json:"table"`
	Column string `json:"column,omitempty"`
	Value  int64  `json:"value"`
	Called bool   `json:"called,omitempty"`
}

func (s *Store) checkpointSequences(ctx context.Context, conn migrationConnection, tables []snapshotTable) ([]checkpointSequence, error) {
	// Include unallocated SQLite identities too. A complete inventory lets the
	// restore reject an omitted high watermark instead of reusing deleted IDs.
	query := "SELECT m.name, '', COALESCE(s.seq, 0) FROM sqlite_schema m LEFT JOIN sqlite_sequence s ON s.name = m.name WHERE m.type = 'table' AND instr(upper(m.sql), 'AUTOINCREMENT') > 0 ORDER BY m.name"
	if s.db.dialect == "postgres" {
		query = "SELECT table_name, column_name, 1 FROM information_schema.columns WHERE table_schema = current_schema() AND is_identity = 'YES' ORDER BY table_name, ordinal_position"
	} else if s.db.dialect != "sqlite" {
		if s.db.dialect == "mysql" {
			// MySQL caches information_schema statistics across transactions.
			// A checkpoint must capture the current allocation high watermark.
			if _, err := conn.ExecContext(ctx, "SET SESSION information_schema_stats_expiry = 0"); err != nil {
				return nil, err
			}
		}
		query = "SELECT c.table_name, c.column_name, COALESCE(t.auto_increment, 1) FROM information_schema.columns c JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name WHERE c.table_schema = DATABASE() AND c.extra LIKE '%auto_increment%' ORDER BY c.table_name, c.ordinal_position"
	}
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	sequences := []checkpointSequence{}
	for rows.Next() {
		var sequence checkpointSequence
		if err := rows.Scan(&sequence.Table, &sequence.Column, &sequence.Value); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		if slices.ContainsFunc(tables, func(table snapshotTable) bool { return table.name == sequence.Table }) {
			sequences = append(sequences, sequence)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if s.db.dialect == "postgres" {
		for index := range sequences {
			sequence := &sequences[index]
			// Names come from the server catalog. Quote each part rather than
			// treating a sequence name from an archive as executable SQL.
			rows, err := conn.QueryContext(ctx, "SELECT n.nspname, c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.oid = pg_get_serial_sequence($1, $2)::regclass", s.checkpointQuote(sequence.Table), sequence.Column)
			if err != nil {
				return nil, err
			}
			var schema, name string
			if !rows.Next() {
				return nil, errors.Join(errors.New("missing checkpoint identity sequence"), rows.Err(), rows.Close())
			}
			if err := rows.Scan(&schema, &name); err != nil {
				return nil, errors.Join(err, rows.Close())
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return nil, err
			}
			rows, err = conn.QueryContext(ctx, "SELECT last_value, is_called FROM "+pgx.Identifier{schema, name}.Sanitize())
			if err != nil {
				return nil, err
			}
			if !rows.Next() {
				return nil, errors.Join(errors.New("missing checkpoint identity value"), rows.Err(), rows.Close())
			}
			if err := rows.Scan(&sequence.Value, &sequence.Called); err != nil {
				return nil, errors.Join(err, rows.Close())
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return nil, err
			}
		}
	}
	return sequences, nil
}

func (s *Store) restoreCheckpointSequences(ctx context.Context, conn migrationConnection, header checkpointSnapshotHeader) error {
	for _, sequence := range header.Sequences {
		if s.db.dialect == "postgres" {
			_, err := conn.ExecContext(ctx, "SELECT setval(pg_get_serial_sequence($1, $2)::regclass, $3, $4)", s.checkpointQuote(sequence.Table), sequence.Column, sequence.Value, sequence.Called)
			if err != nil {
				return err
			}
		} else if s.db.dialect == "sqlite" {
			if _, err := conn.ExecContext(ctx, "DELETE FROM sqlite_sequence WHERE name = ?", sequence.Table); err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, "INSERT INTO sqlite_sequence(name, seq) VALUES (?, ?)", sequence.Table, sequence.Value); err != nil {
				return err
			}
		} else {
			// MySQL requires a literal for this DDL field. The table is validated
			// against the rebuilt catalog and the value is a positive integer.
			if _, err := conn.ExecContext(ctx, "ALTER TABLE "+s.checkpointQuote(sequence.Table)+" AUTO_INCREMENT = "+strconv.FormatInt(sequence.Value, 10)); err != nil {
				return err
			}
		}
	}
	return nil
}
