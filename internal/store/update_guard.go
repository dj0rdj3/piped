package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"piped/internal/problem"
)

var ErrUpdateInProgress = problem.New(problem.Unavailable, "an application update owns this database; wait for its recovery to finish")

type updateAuthorityContext struct{}
type updateMigrationContext struct{}

// WithUpdateAuthority is used only after reading the private installation's
// checkpoint. HTTP input and API keys cannot supply this capability.
func WithUpdateAuthority(ctx context.Context, token string) (context.Context, error) {
	decoded, err := hex.DecodeString(token)
	if err != nil || len(decoded) != 32 {
		return nil, errors.New("invalid update checkpoint authority")
	}
	digest := sha256.Sum256(decoded)
	clear(decoded)
	return context.WithValue(ctx, updateAuthorityContext{}, hex.EncodeToString(digest[:])), nil
}

// WithUpdateMigrationAuthority additionally requires this operation's live
// guard before startup DDL. A failover or wrong mount must not bootstrap an
// unrelated empty database while the candidate's HTTP gate is closed.
func WithUpdateMigrationAuthority(ctx context.Context, token string) (context.Context, error) {
	ctx, err := WithUpdateAuthority(ctx, token)
	if err != nil {
		return nil, err
	}
	return context.WithValue(ctx, updateMigrationContext{}, true), nil
}

func (d *database) checkMigrationGuard(ctx context.Context, conn migrationConnection) error {
	if required, _ := ctx.Value(updateMigrationContext{}).(bool); required {
		return d.requireUpdateGuard(ctx, conn)
	}
	return d.checkUpdateGuard(ctx, conn)
}

func (d *database) checkUpdateGuard(ctx context.Context, conn migrationConnection) error {
	if !d.guarded {
		query := "SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'update_guard'"
		if d.dialect == "postgres" {
			query = "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'update_guard' AND table_type = 'BASE TABLE'"
		} else if d.dialect != "sqlite" {
			query = "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'update_guard' AND table_type = 'BASE TABLE'"
		}
		count, err := migrationCount(ctx, conn, query)
		if err != nil {
			return err
		}
		if count == 0 {
			return nil
		}
	}
	rows, err := conn.QueryContext(ctx, "SELECT token_hash FROM update_guard WHERE id = 1")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var expected string
		if err := rows.Scan(&expected); err != nil {
			return err
		}
		if provided, _ := ctx.Value(updateAuthorityContext{}).(string); provided == "" || provided != expected {
			return ErrUpdateInProgress
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}

func (d *database) claimUpdateGuard(ctx context.Context, conn migrationConnection) error {
	provided, _ := ctx.Value(updateAuthorityContext{}).(string)
	if provided == "" {
		return errors.New("update checkpoint authority is required")
	}
	if err := d.checkUpdateGuard(ctx, conn); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, d.query("INSERT INTO update_guard(id, token_hash) SELECT 1, ? WHERE NOT EXISTS (SELECT 1 FROM update_guard WHERE id = 1)"), provided)
	return err
}

func (d *database) clearUpdateGuard(ctx context.Context, conn migrationConnection) error {
	provided, _ := ctx.Value(updateAuthorityContext{}).(string)
	if provided == "" {
		return errors.New("update checkpoint authority is required")
	}
	if err := d.checkUpdateGuard(ctx, conn); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, d.query("DELETE FROM update_guard WHERE id = 1 AND token_hash = ?"), provided)
	return err
}

func (d *database) requireUpdateGuard(ctx context.Context, conn migrationConnection) error {
	if err := d.checkUpdateGuard(ctx, conn); err != nil {
		return err
	}
	count, err := migrationCount(ctx, conn, "SELECT COUNT(*) FROM update_guard WHERE id = 1")
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("update checkpoint no longer owns this database")
	}
	return nil
}
