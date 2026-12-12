package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Each transaction removes at most 512 KiB of ordinary output, two bounded
// archive blocks, or one host's metadata. Commit progress even when a later
// batch cannot finish within the maintenance worker's storage budget.
func (s *Store) PurgeRuns(ctx context.Context, before int64) error {
	progressed := false
	for range 128 {
		if err := ctx.Err(); err != nil {
			if progressed {
				return nil
			}
			return err
		}
		more, err := s.purgeRunBatch(ctx, before)
		if err != nil {
			return err
		}
		if !more {
			return nil
		}
		progressed = true
	}
	return nil
}

func (s *Store) purgeRunBatch(ctx context.Context, before int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var run string
	err = tx.QueryRowContext(ctx, `SELECT id FROM runs WHERE finished_at > 0 AND finished_at < ? ORDER BY finished_at, id LIMIT 1`, before).Scan(&run)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var host string
	err = tx.QueryRowContext(ctx, `SELECT host_id FROM run_hosts WHERE run_id = ? ORDER BY position, host_id LIMIT 1`, run).Scan(&host)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE id = ?`, run); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	if err != nil {
		return false, err
	}
	for _, output := range []struct{ selectIDs, deleteRows string }{
		{`SELECT id FROM run_output WHERE run_id = ? AND host_id = ? ORDER BY id LIMIT 128`, `DELETE FROM run_output WHERE run_id = ? AND host_id = ? AND id IN (`},
		{`SELECT first_id FROM run_output_archives WHERE run_id = ? AND host_id = ? ORDER BY first_id LIMIT 2`, `DELETE FROM run_output_archives WHERE run_id = ? AND host_id = ? AND first_id IN (`},
	} {
		removed, err := purgeOutputBatch(ctx, tx, run, host, output.selectIDs, output.deleteRows)
		if err != nil {
			return false, err
		}
		if removed {
			return true, tx.Commit()
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM run_hosts WHERE run_id = ? AND host_id = ?`, run, host); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func purgeOutputBatch(ctx context.Context, tx *transaction, run, host, selectIDs, deleteRows string) (bool, error) {
	rows, err := tx.QueryContext(ctx, selectIDs, run, host)
	if err != nil {
		return false, err
	}
	placeholders := []string{}
	args := []any{run, host}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return false, err
		}
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	if len(placeholders) == 0 {
		return false, nil
	}
	// Both SQL fragments come exclusively from the two fixed definitions above;
	// every stored identifier and cursor is a bound value.
	_, err = tx.ExecContext(ctx, deleteRows+strings.Join(placeholders, ",")+")", args...)
	return true, err
}
