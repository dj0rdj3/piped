package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func scanAccount(row interface{ Scan(...any) error }) (Account, error) {
	var u Account
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.CreatedAt, &u.Settings.TerminalFont, &u.Settings.TerminalFontSize, &u.Settings.AccentColor)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

func (s *Store) UserByName(ctx context.Context, username string) (Account, error) {
	return scanAccount(s.db.QueryRowContext(ctx, "SELECT id, username, password_hash, created_at, terminal_font, terminal_font_size, accent_color FROM users WHERE lower(username) = lower(?)", username))
}

// Users uses the same transaction for fresh authority and public rows.
func (s *Store) Users(ctx context.Context, actor Actor) ([]User, error) {
	tx, err := s.beginAuthorized(ctx, actor, ScopeUsersRead)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	users, err := readUsers(ctx, tx, actor, nil)
	if err != nil {
		return nil, err
	}
	return users, tx.Commit()
}

func insertUser(ctx context.Context, tx *transaction, username, hash string) (Account, error) {
	now := time.Now().Unix()
	query := "INSERT INTO users(username, password_hash, created_at) VALUES (?, ?, ?)"
	var id int64
	var err error
	if tx.database.dialect == "postgres" {
		err = tx.QueryRowContext(ctx, query+" RETURNING id", username, hash, now).Scan(&id)
	} else {
		var result sql.Result
		result, err = tx.ExecContext(ctx, query, username, hash, now)
		if err == nil {
			id, err = result.LastInsertId()
		}
	}
	if uniqueViolation(err) {
		return Account{}, ErrConflict
	}
	if err != nil {
		return Account{}, err
	}
	if err := refreshListEntry(ctx, tx, "users", userListID(id)); err != nil {
		return Account{}, err
	}
	return Account{User: User{ID: id, Username: username, CreatedAt: now, Settings: DefaultUserSettings()}, PasswordHash: hash}, err
}

func (s *Store) InitAdmin(ctx context.Context, username, hash string) (Account, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Account{}, err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		return Account{}, err
	}
	if count != 0 {
		return Account{}, ErrInitialized
	}
	u, err := insertUser(ctx, tx, username, hash)
	if err != nil {
		return Account{}, err
	}
	return u, tx.Commit()
}

func (s *Store) CreateUser(ctx context.Context, actor Actor, username, hash string) (Account, error) {
	tx, err := s.beginAuthorized(ctx, actor, ScopeUsersWrite)
	if err != nil {
		return Account{}, err
	}
	defer tx.Rollback()
	u, err := insertUser(ctx, tx.transaction, username, hash)
	if err != nil {
		return Account{}, err
	}
	return u, tx.Commit()
}

func (s *Store) DeleteUser(ctx context.Context, actor Actor, id int64) error {
	tx, err := s.beginAuthorized(ctx, actor, ScopeUsersWrite)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		return err
	}
	if count <= 1 {
		return ErrLastUser
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id)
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
	if err := refreshListEntry(ctx, tx, "users", userListID(id)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM list_entries WHERE kind = 'keys' AND owner_id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ChangePassword(ctx context.Context, actor Actor, id int64, hash string) error {
	tx, err := s.beginAuthorized(ctx, actor, ScopeUsersWrite)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE users SET password_hash = ? WHERE id = ?", hash, id)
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
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM api_keys WHERE user_id = ?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM list_entries WHERE kind = 'keys' AND owner_id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// ReauthenticationHash is a private browser-only password verification read.
// The following mutation still rechecks the same password version transactionally.
func (s *Store) ReauthenticationHash(ctx context.Context, actor Actor) (string, error) {
	if actor.SessionHash() == "" {
		return "", ErrUnauthorized
	}
	tx, err := s.beginAuthorized(ctx, actor, "")
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var hash string
	if err := tx.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, actor.ID).Scan(&hash); err != nil {
		return "", err
	}
	return hash, tx.Commit()
}
