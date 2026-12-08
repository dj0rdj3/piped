package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	pluginmodel "piped/internal/plugins/model"
)

func pluginConnectionTrust(ctx context.Context, tx writeTransaction, plugin string) (map[string]bool, error) {
	var document string
	err := tx.QueryRowContext(ctx, `SELECT verification FROM plugin_connection_trust WHERE plugin_id = ?`, plugin).Scan(&document)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	values := pluginmodel.CertificateVerification{}
	if err := json.Unmarshal([]byte(document), &values); err != nil {
		return nil, errors.New("invalid stored connection verification policy")
	}
	return values, nil
}

// InheritPluginConnectionTrust runs only for an approved archive at startup.
// An absent policy for existing settings identifies a legacy installation. A
// saved policy (including {}) prevents inheriting an exception on new settings.
func (s *Store) InheritPluginConnectionTrust(ctx context.Context, plugin string, verification map[string]bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var policy sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT t.plugin_id FROM plugin_settings s LEFT JOIN plugin_connection_trust t ON t.plugin_id = s.plugin_id WHERE s.plugin_id = ?`, plugin).Scan(&policy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if policy.Valid {
		return nil
	}
	encoded, _ := json.Marshal(verification)
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_connection_trust(plugin_id, verification) VALUES(?, ?)`, plugin, string(encoded)); err != nil {
		return err
	}
	return tx.Commit()
}
