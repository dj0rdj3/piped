package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"piped/internal/problem"
)

var ErrPluginSecretsChanged = problem.New(problem.Conflict, "plugin secrets changed; refresh and try again")

func pluginSecretMetadata(ctx context.Context, tx writeTransaction, plugin string) (PluginSecrets, error) {
	result := PluginSecrets{Names: []string{}, VerifyCertificates: map[string]bool{}}
	err := tx.QueryRowContext(ctx, `SELECT version FROM plugin_settings WHERE plugin_id = ?`, plugin).Scan(&result.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	result.VerifyCertificates, err = pluginConnectionTrust(ctx, tx, plugin)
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

// requiredScopes protects configuration later consumed by a delegated schedule.
// Recheck those scopes inside the same transaction as the secret update.
func (s *Store) SavePluginSecrets(ctx context.Context, actor Actor, plugin string, version int64, changes []PluginSecretChange, requiredScopes []string) (PluginSecrets, error) {
	return s.SavePluginConnection(ctx, actor, plugin, version, changes, nil, requiredScopes)
}

// SavePluginConnection commits ciphertext and trust policy under one version and
// fresh authority check. The manager validates connection IDs against approval.
func (s *Store) SavePluginConnection(ctx context.Context, actor Actor, plugin string, version int64, changes []PluginSecretChange, verification map[string]bool, requiredScopes []string) (PluginSecrets, error) {
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsWrite)
	if err != nil {
		return PluginSecrets{}, err
	}
	defer tx.Rollback()
	for _, scope := range requiredScopes {
		if err := authorize(ctx, tx, actor, scope); err != nil {
			return PluginSecrets{}, err
		}
	}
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
	for connection, verify := range verification {
		current.VerifyCertificates[connection] = verify
	}
	encoded, _ := json.Marshal(current.VerifyCertificates)
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_connection_trust WHERE plugin_id = ?`, plugin); err != nil {
		return current, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_connection_trust(plugin_id, verification) VALUES(?, ?)`, plugin, string(encoded)); err != nil {
		return current, err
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

// PluginSecretsSnapshot reads ciphertext for a transient connection test under
// one fresh authorization and version check. A negative version selects the
// current snapshot for internal broker requests. It never changes stored values.
func (s *Store) PluginSecretsSnapshot(ctx context.Context, actor Actor, plugin string, version int64) (map[string][]byte, error) {
	snapshot, err := s.PluginConnectionSnapshot(ctx, actor, plugin, version)
	return snapshot.Secrets, err
}

// PluginConnectionSnapshot binds connection credentials and trust in one fresh,
// versioned transaction. Brokers never combine separately read revisions.
func (s *Store) PluginConnectionSnapshot(ctx context.Context, actor Actor, plugin string, version int64) (PluginConnectionSnapshot, error) {
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsSecrets)
	if err != nil {
		return PluginConnectionSnapshot{}, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actor, ScopePluginsInvoke); err != nil {
		return PluginConnectionSnapshot{}, err
	}
	current, err := pluginSecretMetadata(ctx, tx, plugin)
	if err != nil {
		return PluginConnectionSnapshot{}, err
	}
	if version >= 0 && current.Version != version {
		return PluginConnectionSnapshot{}, ErrPluginSecretsChanged
	}
	rows, err := tx.QueryContext(ctx, `SELECT name, encrypted_value FROM plugin_secrets WHERE plugin_id = ?`, plugin)
	if err != nil {
		return PluginConnectionSnapshot{}, err
	}
	defer rows.Close()
	values := map[string][]byte{}
	for rows.Next() {
		var name string
		var ciphertext []byte
		if err := rows.Scan(&name, &ciphertext); err != nil {
			return PluginConnectionSnapshot{}, err
		}
		values[name] = ciphertext
	}
	if err := rows.Err(); err != nil {
		return PluginConnectionSnapshot{}, err
	}
	return PluginConnectionSnapshot{Secrets: values, VerifyCertificates: current.VerifyCertificates}, tx.Commit()
}
