package store

import (
	"context"
	"piped/internal/access"
)

func (s *Store) CreateSession(ctx context.Context, user Account, hash string, now, expires int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO sessions(token_hash, user_id, created_at, expires_at)
		SELECT ?, id, ?, ? FROM users WHERE id = ? AND password_hash = ?`, hash, now, expires, user.ID, user.PasswordHash)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrUnauthorized
	}
	return tx.Commit()
}

func (s *Store) Session(ctx context.Context, hash string, now int64) (Actor, error) {
	u, err := scanAccount(s.db.QueryRowContext(ctx, `SELECT u.id, u.username, u.password_hash, u.created_at, u.terminal_font, u.terminal_font_size, u.accent_color
		FROM users u JOIN sessions s ON s.user_id = u.id WHERE s.token_hash = ? AND s.expires_at > ?`, hash, now))
	return access.Authenticated(u, access.SessionIdentity{Hash: hash}), err
}

func (s *Store) DeleteSession(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", hash)
	return err
}

func (s *Store) PurgeSessions(ctx context.Context, now int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", now)
	return err
}
