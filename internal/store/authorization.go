package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// authorizedTransaction can only be constructed after fresh authority is checked
// under the writer lock. Privileged resource readers require this capability.
type authorizedTransaction struct{ *transaction }

// writeTransaction is used only by private helpers shared with fenced service
// operations. It conveys no user authority by itself.
type writeTransaction interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	queryStrings(context.Context, string, ...any) ([]string, error)
}

// beginAuthorized checks fresh session/key authority under the same database
// lock as the operation. Callers still own rollback and commit on success.
func (s *Store) beginAuthorized(ctx context.Context, actor Actor, scope string) (*authorizedTransaction, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := authorize(ctx, tx, actor, scope); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return &authorizedTransaction{transaction: tx}, nil
}

func authorize(ctx context.Context, tx writeTransaction, actor Actor, scope string) error {
	if invocation, plugin := actor.PluginCaller(); plugin {
		if err := authorize(ctx, tx, invocation, ScopePluginsInvoke); err != nil {
			return err
		}
	}
	if actor.Schedule().Configuration != "" {
		var scopes string
		err := tx.QueryRowContext(ctx, `SELECT p.scopes FROM plugin_schedules p JOIN users u ON u.id = p.owner_id WHERE p.plugin_id = ? AND p.package_hash = ? AND p.action = ? AND p.version = ? AND p.owner_id = ? AND p.enabled = 1`, actor.Schedule().Configuration, actor.Schedule().Approval, actor.Schedule().Action, actor.Schedule().Version, actor.ID).Scan(&scopes)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if !HasScope(strings.Split(scopes, ","), scope) {
			return ErrForbidden
		}
		return nil
	}
	if actor.APIKeyHash() != "" {
		var scopes, passwordHash string
		err := tx.QueryRowContext(ctx, `
			SELECT k.scopes, u.password_hash FROM api_keys k JOIN users u ON u.id = k.user_id
			WHERE k.token_hash = ? AND k.purpose = ? AND u.id = ? AND (k.expires_at IS NULL OR k.expires_at > ?)
		`, actor.APIKeyHash(), actor.APIKeyPurpose(), actor.ID, time.Now().Unix()).Scan(&scopes, &passwordHash)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if !actor.MatchesPasswordVersion(passwordHash) {
			return ErrUnauthorized
		}
		if !HasScope(strings.Split(scopes, ","), scope) {
			return ErrForbidden
		}
		return nil
	}
	var passwordHash string
	err := tx.QueryRowContext(ctx, `SELECT u.password_hash FROM users u JOIN sessions s ON s.user_id = u.id
		WHERE u.id = ? AND s.token_hash = ? AND s.expires_at > ?`,
		actor.ID, actor.SessionHash(), time.Now().Unix()).Scan(&passwordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	if !actor.MatchesPasswordVersion(passwordHash) {
		return ErrUnauthorized
	}
	return nil
}

func (s *Store) Authorize(ctx context.Context, actor Actor, scope string) error {
	tx, err := s.beginAuthorized(ctx, actor, scope)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return nil
}
