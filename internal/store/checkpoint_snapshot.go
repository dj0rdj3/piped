package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

type checkpointSnapshotHeader struct {
	Format    int                  `json:"format"`
	Database  DatabaseVersion      `json:"database"`
	Tables    []checkpointTable    `json:"tables"`
	Sequences []checkpointSequence `json:"sequences"`
}

type checkpointTable struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Rows    int64    `json:"rows"`
}

// ExportUpdateSnapshot includes sessions and coordination metadata needed for an
// exact rollback. Manual exports keep their existing format and revoke transport
// sessions on restore. The guard is deliberately retained in the live database.
func (s *Store) ExportUpdateSnapshot(ctx context.Context, output io.Writer, includeFiles func(DatabaseVersion) error) error {
	return s.checkpointConnection(ctx, func(conn *sql.Conn) error {
		var options *sql.TxOptions
		if s.db.dialect != "sqlite" {
			options = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
		}
		tx, err := conn.BeginTx(ctx, options)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if s.db.adapter().writerLock {
			var id int
			if err := tx.QueryRowContext(ctx, "SELECT id FROM store_lock WHERE id = 1 FOR UPDATE").Scan(&id); err != nil {
				return err
			}
		}
		if err := s.db.claimUpdateGuard(ctx, tx); err != nil {
			return err
		}
		version, err := s.databaseVersionAt(ctx, tx, migrations)
		if err != nil {
			return err
		}
		if version.Pending != 0 {
			return errors.New("update backup requires the running application's complete migration history")
		}
		tables, err := s.checkpointTables(ctx, tx, migrations)
		if err != nil {
			return err
		}
		if err := s.validateCheckpointSource(tables); err != nil {
			return err
		}
		if err := s.checkpointDependencies(ctx, tx, tables); err != nil {
			return err
		}
		encoder := json.NewEncoder(output)
		header := checkpointSnapshotHeader{Format: 1, Database: version}
		header.Sequences, err = s.checkpointSequences(ctx, tx, tables)
		if err != nil {
			return err
		}
		for _, table := range tables {
			count, err := migrationCount(ctx, tx, "SELECT COUNT(*) FROM "+s.checkpointQuote(table.name))
			if err != nil {
				return err
			}
			header.Tables = append(header.Tables, checkpointTable{Name: table.name, Columns: strings.Split(table.columns, ","), Rows: int64(count)})
		}
		if err := encoder.Encode(header); err != nil {
			return err
		}
		for _, table := range tables {
			if err := encoder.Encode(snapshotRecord{Table: table.name, Columns: strings.Split(table.columns, ",")}); err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, "SELECT "+s.checkpointColumns(table.columns)+" FROM "+s.checkpointQuote(table.name)) // #nosec G202 -- checkpointTables admits only embedded migration table names and regex-validated column identifiers; each is dialect-quoted. No request or archive identifier enters this query.
			if err != nil {
				return err
			}
			if err := exportSnapshotRows(encoder, rows); err != nil {
				return err
			}
		}
		if includeFiles != nil {
			if err := includeFiles(version); err != nil {
				return err
			}
		}
		// Publication of checkpoint readiness happens only after this succeeds.
		// A lost SQL session must never leave a usable mixed file/database backup.
		return tx.Commit()
	})
}

func (s *Store) checkpointColumns(columns string) string {
	names := strings.Split(columns, ",")
	for index, name := range names {
		names[index] = s.checkpointQuote(name)
	}
	return strings.Join(names, ",")
}

// ReleaseUpdateGuard is used only when the coordinated updater has durably
// committed the new version or finished restoring the previous installation.
func ReleaseUpdateGuard(ctx context.Context, settings Config) error {
	storage, err := openCheckpointStore(ctx, settings)
	if err != nil {
		return err
	}
	defer storage.Close()
	// The candidate already owns execution when readiness succeeds. Releasing
	// its write guard needs writer ordering, not a competing execution lease.
	tx, err := storage.db.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if storage.db.adapter().writerLock {
		var id int
		if err := tx.QueryRowContext(ctx, "SELECT id FROM store_lock WHERE id = 1 FOR UPDATE").Scan(&id); err != nil {
			return err
		}
	}
	if err := storage.db.clearUpdateGuard(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateGuardActive is polled only while an upgrade is waiting to commit.
// A file rename alone does not prove that its directory sync has finished.
// Reopening HTTP writes also requires the subsequent durable SQL guard release.
func (s *Store) UpdateGuardActive(ctx context.Context) (bool, error) {
	if err := s.db.checkUpdateGuard(ctx, s.db.DB); err != nil {
		return false, err
	}
	count, err := migrationCount(ctx, s.db.DB, "SELECT COUNT(*) FROM update_guard WHERE id = 1")
	return count != 0, err
}
