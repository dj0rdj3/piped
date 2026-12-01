package store

import (
	"context"
	"database/sql"
	"errors"

	"piped/internal/problem"
)

var ErrPluginSecretsChanged = problem.New(problem.Conflict, "plugin secrets changed; refresh and try again")

type PluginSecrets struct {
	Version int64    `json:"version"`
	Names   []string `json:"secret_names"`
}

// PluginSecretChange carries ciphertext only. A nil value removes the named slot.
type PluginSecretChange struct {
	Name       string
	Ciphertext []byte
}

func pluginSecretMetadata(ctx context.Context, tx writeTransaction, plugin string) (PluginSecrets, error) {
	result := PluginSecrets{Names: []string{}}
	err := tx.QueryRowContext(ctx, `SELECT version FROM plugin_settings WHERE plugin_id = ?`, plugin).Scan(&result.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	result.Names, err = tx.queryStrings(ctx, `SELECT name FROM plugin_secrets WHERE plugin_id = ? ORDER BY name`, plugin)
	return result, err
}

func (s *Store) PluginSecretMetadata(ctx context.Context, actor Actor, plugin string) (PluginSecrets, error) {
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsRead)
	if err != nil {
		return PluginSecrets{}, err
	}
	defer tx.Rollback()
	result, err := pluginSecretMetadata(ctx, tx, plugin)
	if err != nil {
		return result, err
	}
	return result, tx.Commit()
}

func (s *Store) SavePluginSecrets(ctx context.Context, actor Actor, plugin string, version int64, changes []PluginSecretChange) (PluginSecrets, error) {
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsWrite)
	if err != nil {
		return PluginSecrets{}, err
	}
	defer tx.Rollback()
	current, err := pluginSecretMetadata(ctx, tx, plugin)
	if err != nil {
		return current, err
	}
	if current.Version != version {
		return current, ErrPluginSecretsChanged
	}
	if version == 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO plugin_settings(plugin_id, version) VALUES(?, 1)`, plugin)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE plugin_settings SET version = version + 1 WHERE plugin_id = ?`, plugin)
	}
	if err != nil {
		return current, err
	}
	for _, change := range changes {
		if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_secrets WHERE plugin_id = ? AND name = ?`, plugin, change.Name); err != nil {
			return current, err
		}
		if change.Ciphertext != nil {
			if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_secrets(plugin_id, name, encrypted_value) VALUES(?, ?, ?)`, plugin, change.Name, change.Ciphertext); err != nil {
				return current, err
			}
		}
	}
	result, err := pluginSecretMetadata(ctx, tx, plugin)
	if err != nil {
		return result, err
	}
	if len(result.Names) > 16 {
		return result, problem.New(problem.Invalid, "store at most 16 plugin secrets")
	}
	return result, tx.Commit()
}

// PluginSecret is backend-only access, authorized transactionally. It is never
// registered as a transport handler and never reads application credentials.
func (s *Store) PluginSecret(ctx context.Context, actor Actor, plugin, name string) ([]byte, error) {
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsSecrets)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actor, ScopePluginsInvoke); err != nil {
		return nil, err
	}
	var ciphertext []byte
	if err := tx.QueryRowContext(ctx, `SELECT encrypted_value FROM plugin_secrets WHERE plugin_id = ? AND name = ?`, plugin, name).Scan(&ciphertext); err != nil {
		return nil, err
	}
	return ciphertext, tx.Commit()
}
