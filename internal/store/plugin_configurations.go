package store

import (
	"context"

	"piped/internal/problem"
)

type PluginConfiguration struct {
	ID       string `json:"id"`
	PluginID string `json:"plugin_id"`
	Name     string `json:"name"`
}

// LoadPluginConfigurations is startup-only metadata, never a transport handler.
// Runtime entries inherit code and grants from an approved package, not this table.
func (s *Store) LoadPluginConfigurations(ctx context.Context) ([]PluginConfiguration, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, plugin_id, name FROM plugin_configurations UNION ALL SELECT plugin_id, plugin_id, '' FROM plugin_removed_defaults ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := []PluginConfiguration{}
	for rows.Next() {
		var value PluginConfiguration
		if err := rows.Scan(&value.ID, &value.PluginID, &value.Name); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

func (s *Store) CreatePluginConfiguration(ctx context.Context, actor Actor, value PluginConfiguration) error {
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsWrite)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_configurations WHERE plugin_id = ?`, value.PluginID).Scan(&count); err != nil {
		return err
	}
	var removed int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_removed_defaults WHERE plugin_id = ?`, value.PluginID).Scan(&removed); err != nil {
		return err
	}
	if count >= 31+removed {
		return problem.New(problem.Invalid, "use at most 32 configurations per plugin")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_configurations(id, plugin_id, name) VALUES(?, ?, ?)`, value.ID, value.PluginID, value.Name); err != nil {
		return err
	}
	return tx.Commit()
}

// Removing a configuration stops its delegated work and clears encrypted
// connection values. Imported hosts remain ordinary, editable Piped hosts.
func (s *Store) DeletePluginConfiguration(ctx context.Context, actor Actor, plugin, id string, requiredScopes []string) error {
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsWrite)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, scope := range requiredScopes {
		if err := authorize(ctx, tx, actor, scope); err != nil {
			return err
		}
	}
	if id == plugin {
		var removed int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_removed_defaults WHERE plugin_id = ?`, plugin).Scan(&removed); err != nil {
			return err
		}
		if removed != 0 {
			return problem.New(problem.Missing, "plugin configuration not found")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_removed_defaults(plugin_id) VALUES(?)`, plugin); err != nil {
			return err
		}
		for _, table := range []string{"plugin_secrets", "plugin_settings"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE plugin_id = ?`, plugin); err != nil {
				return err
			}
		}
		// The default namespace also owns the shared schedule and notification
		// subscription. Clear only its execution state, keeping those options.
		if _, err := tx.ExecContext(ctx, `UPDATE plugin_action_reports SET attempt_id = '', runtime_id = '', state = 'never', started_at = 0, finished_at = 0, notification = 'disabled' WHERE plugin_id = ?`, plugin); err != nil {
			return err
		}
		return tx.Commit()
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_configurations WHERE id = ? AND plugin_id = ?`, id, plugin).Scan(&count); err != nil {
		return err
	}
	if count != 1 {
		return problem.New(problem.Missing, "plugin configuration not found")
	}
	for _, table := range []string{"plugin_schedules", "plugin_action_reports", "plugin_secrets", "plugin_settings"} {
		// Table names are fixed host constants, never client input.
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE plugin_id = ?`, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_configurations WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}
