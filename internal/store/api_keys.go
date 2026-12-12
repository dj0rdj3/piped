package store

import (
	"context"
	"database/sql"
	"errors"
	"piped/internal/access"
	"strings"
	"time"
)

const (
	ScopePluginsRead      = access.ScopePluginsRead
	ScopePluginsInvoke    = access.ScopePluginsInvoke
	ScopePluginsWrite     = access.ScopePluginsWrite
	ScopePluginsSecrets   = access.ScopePluginsSecrets
	ScopeJobsRead         = access.ScopeJobsRead
	ScopeJobsWrite        = access.ScopeJobsWrite
	ScopeHostsRead        = access.ScopeHostsRead
	ScopeHostsWrite       = access.ScopeHostsWrite
	ScopeUsersRead        = access.ScopeUsersRead
	ScopeUsersWrite       = access.ScopeUsersWrite
	ScopeCredentialsRead  = access.ScopeCredentialsRead
	ScopeCredentialsWrite = access.ScopeCredentialsWrite
)

func HasScope(scopes []string, required string) bool {
	for _, scope := range scopes {
		if scope == required {
			return true
		}
	}
	return false
}

// ResolveAPIKey never selects or returns a raw token: only a SHA-256 digest is
// persisted. Ownership, expiry, and scopes are rechecked in write transactions.
func (s *Store) ResolveAPIKey(ctx context.Context, hash string, now int64) (Actor, error) {
	var account Account
	var scopes, purpose string
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.password_hash, u.created_at, u.terminal_font, u.terminal_font_size, u.accent_color, k.scopes, k.purpose
		FROM api_keys k JOIN users u ON u.id = k.user_id
		WHERE k.token_hash = ? AND (k.expires_at IS NULL OR k.expires_at > ?)
	`, hash, now).Scan(&account.ID, &account.Username, &account.PasswordHash, &account.CreatedAt, &account.Settings.TerminalFont, &account.Settings.TerminalFontSize, &account.Settings.AccentColor, &scopes, &purpose)
	if errors.Is(err, sql.ErrNoRows) {
		return Actor{}, ErrUnauthorized
	}
	if err != nil {
		return Actor{}, err
	}
	actor := access.Authenticated(account, access.KeyIdentity{Hash: hash, Purpose: purpose})
	actor.Scopes = strings.Split(scopes, ",")
	return actor, nil
}

// CreateLocalAPIKey is exclusively for the CLI, whose authority is access to the
// configured database credentials or private SQLite file. It still checks the owner.
// Keep internal capabilities off reflected method sets so production linking can
// omit them even when a dependency uses dynamic method lookup.
func CreateLocalAPIKey(ctx context.Context, s *Store, user Account, key APIKey, hash string) error {
	if key.UserID != user.ID {
		return ErrUnauthorized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO api_keys(id, user_id, name, token_hash, scopes, created_at, expires_at)
		SELECT ?, id, ?, ?, ?, ?, ? FROM users WHERE id = ? AND password_hash = ?
	`, key.ID, key.Name, hash, strings.Join(key.Scopes, ","), key.CreatedAt, key.ExpiresAt, user.ID, user.PasswordHash)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrUnauthorized
	}
	return tx.Commit()
}

// RevokeLocalAPIKey is CLI-only; authority comes from access to the private
// database configuration or SQLite file. Browser management excludes these keys.
func RevokeLocalAPIKey(ctx context.Context, s *Store, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "DELETE FROM api_keys WHERE id = ? AND purpose = 'development'", id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func (s *Store) PurgeAPIKeys(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM api_keys WHERE expires_at <= ?", now.Unix()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM list_entries WHERE kind = 'keys' AND id NOT IN (SELECT id FROM api_keys)"); err != nil {
		return err
	}
	return tx.Commit()
}

// Personal key management requires a fresh browser session, never a bearer key.
func (s *Store) beginKeyManagement(ctx context.Context, actor Actor) (*authorizedTransaction, error) {
	if actor.APIKeyHash() != "" || actor.SessionHash() == "" {
		return nil, ErrForbidden
	}
	return s.beginAuthorized(ctx, actor, "")
}

func (s *Store) UserAPIKeys(ctx context.Context, actor Actor) ([]APIKey, error) {
	tx, err := s.beginKeyManagement(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	keys, err := readKeys(ctx, tx, actor, nil)
	if err != nil {
		return nil, err
	}
	return keys, tx.Commit()
}

func readKeys(ctx context.Context, tx *authorizedTransaction, actor Actor, ids []string) ([]APIKey, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, name, scopes, created_at, COALESCE(expires_at, 0) FROM api_keys
		WHERE user_id = ? AND purpose = 'production'`+listIDCondition("id", ids)+` ORDER BY created_at DESC, id`, append([]any{actor.ID}, listIDArgs(ids)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []APIKey{}
	for rows.Next() {
		key := APIKey{UserID: actor.ID, Username: actor.Username}
		var scopes string
		if err := rows.Scan(&key.ID, &key.Name, &scopes, &key.CreatedAt, &key.ExpiresAt); err != nil {
			return nil, err
		}
		key.Scopes = strings.Split(scopes, ",")
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (s *Store) CreateUserAPIKey(ctx context.Context, actor Actor, key APIKey, hash string) error {
	if key.UserID != actor.ID || key.Purpose != "production" {
		return ErrForbidden
	}
	tx, err := s.beginKeyManagement(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	expiry := sql.NullInt64{Int64: key.ExpiresAt, Valid: key.ExpiresAt != 0}
	_, err = tx.ExecContext(ctx, `INSERT INTO api_keys(id, user_id, name, token_hash, scopes, created_at, expires_at, purpose)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'production')`, key.ID, actor.ID, key.Name, hash, strings.Join(key.Scopes, ","), key.CreatedAt, expiry)
	if err != nil {
		return err
	}
	if err := refreshListEntry(ctx, tx, "keys", key.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RevokeUserAPIKey(ctx context.Context, actor Actor, id string) error {
	tx, err := s.beginKeyManagement(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !validLookupID(id) {
		return ErrNotFound
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM api_keys WHERE id = ? AND user_id = ? AND purpose = 'production'", id, actor.ID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrNotFound
	}
	if err := refreshListEntry(ctx, tx, "keys", id); err != nil {
		return err
	}
	return tx.Commit()
}
