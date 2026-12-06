package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"piped/internal/problem"
)

// PluginActionReport is host-owned: guests can configure a target, but cannot
// forge execution times, outcomes or notification delivery results.
type PluginActionReport struct {
	Action       string `json:"action"`
	TargetID     string `json:"target_id"`
	Version      int64  `json:"version"`
	State        string `json:"state"`
	StartedAt    int64  `json:"started_at"`
	FinishedAt   int64  `json:"finished_at"`
	Notification string `json:"notification"`
	RuntimeID    string `json:"-"`
}

type PluginReportOptions struct {
	Action        string `json:"action"`
	TargetID      string `json:"target_id"`
	TargetVersion int64  `json:"target_version"`
	Version       int64  `json:"version"`
}

func readPluginReport(ctx context.Context, tx writeTransaction, id, action string) (PluginActionReport, error) {
	value := PluginActionReport{Action: action, State: "never", Notification: "disabled"}
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(target_id, ''), version, state, started_at, finished_at, notification, runtime_id FROM plugin_action_reports WHERE plugin_id = ? AND action = ?`, id, action).Scan(&value.TargetID, &value.Version, &value.State, &value.StartedAt, &value.FinishedAt, &value.Notification, &value.RuntimeID)
	if errors.Is(err, sql.ErrNoRows) {
		return value, nil
	}
	return value, err
}

func ensurePluginReport(ctx context.Context, tx writeTransaction, id, action string) error {
	// Authorized write transactions serialize on all supported databases.
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_action_reports WHERE plugin_id = ? AND action = ?`, id, action).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO plugin_action_reports(plugin_id, action) VALUES(?, ?)`, id, action)
	return err
}

func (s *Store) PluginReport(ctx context.Context, actor Actor, id, optionsID, action string) (PluginActionReport, error) {
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsInvoke)
	if err != nil {
		return PluginActionReport{}, err
	}
	defer tx.Rollback()
	value, err := readPluginReport(ctx, tx, id, action)
	if err != nil || optionsID == id {
		return value, err
	}
	options, err := readPluginReport(ctx, tx, optionsID, action)
	value.TargetID, value.Version = options.TargetID, options.Version
	return value, err
}

func (s *Store) SavePluginReport(ctx context.Context, actor Actor, id, hash string, input PluginReportOptions) (PluginActionReport, error) {
	if actor.SchedulePlugin != "" || input.Version < 0 || input.TargetVersion < 0 {
		return PluginActionReport{}, ErrForbidden
	}
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsWrite)
	if err != nil {
		return PluginActionReport{}, err
	}
	defer tx.Rollback()
	for _, scope := range []string{ScopePluginsInvoke, ScopeNotificationsRead, ScopeNotificationsWrite} {
		if err := authorize(ctx, tx, actor, scope); err != nil {
			return PluginActionReport{}, err
		}
	}
	if err := ensurePluginReport(ctx, tx, id, input.Action); err != nil {
		return PluginActionReport{}, err
	}
	current, err := readPluginReport(ctx, tx, id, input.Action)
	if err != nil {
		return current, err
	}
	if current.Version != input.Version {
		return current, problem.New(problem.Conflict, "plugin notification options changed; reload and try again")
	}
	var target any
	if input.TargetID != "" {
		value, err := scanNotification(tx.QueryRowContext(ctx, `SELECT `+notificationColumns+` FROM notification_targets WHERE id = ?`, input.TargetID))
		if err != nil {
			return current, err
		}
		if !value.Enabled || value.Version != input.TargetVersion {
			return current, ErrNotificationChanged
		}
		target = input.TargetID
	}
	_, err = tx.ExecContext(ctx, `UPDATE plugin_action_reports SET target_id = ?, owner_id = ?, package_hash = ?, version = version + 1 WHERE plugin_id = ? AND action = ?`, target, actor.ID, hash, id, input.Action)
	if err != nil {
		return current, err
	}
	current.TargetID, current.Version = input.TargetID, current.Version+1
	return current, tx.Commit()
}

// BeginPluginReport snapshots the explicitly enabled target at admission. Neither
// target edits nor deletion of its enabling user can redirect an in-flight event.
func (s *Store) BeginPluginReport(ctx context.Context, actor Actor, id, optionsID, hash, action, runtimeID, attempt string) (*NotificationTarget, error) {
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsInvoke)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := ensurePluginReport(ctx, tx, id, action); err != nil {
		return nil, err
	}
	if optionsID != id {
		if err := ensurePluginReport(ctx, tx, optionsID, action); err != nil {
			return nil, err
		}
	}
	var targetID, packageHash string
	var owner sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(target_id, ''), owner_id, package_hash FROM plugin_action_reports WHERE plugin_id = ? AND action = ?`, optionsID, action).Scan(&targetID, &owner, &packageHash); err != nil {
		return nil, err
	}
	var target *NotificationTarget
	if targetID != "" && owner.Valid && packageHash == hash {
		value, err := scanNotification(tx.QueryRowContext(ctx, `SELECT `+notificationColumns+` FROM notification_targets WHERE id = ?`, targetID))
		if err != nil {
			return nil, err
		}
		if value.Enabled {
			value.Secrets, err = notificationSecretValues(ctx, tx, targetID)
			if err != nil {
				return nil, err
			}
			target = &value
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE plugin_action_reports SET attempt_id = ?, runtime_id = ?, state = 'running', started_at = ?, finished_at = 0, notification = 'disabled' WHERE plugin_id = ? AND action = ?`, attempt, runtimeID, time.Now().Unix(), id, action)
	if err != nil {
		return nil, err
	}
	return target, tx.Commit()
}

// Internal worker completion is fenced by attempt ID, never exposed to guests.
func (s *Store) FinishPluginReport(ctx context.Context, id, action, attempt, state, notification string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE plugin_action_reports SET state = ?, finished_at = ?, notification = ? WHERE plugin_id = ? AND action = ? AND attempt_id = ?`, state, time.Now().Unix(), notification, id, action, attempt)
	return err
}

func (s *Store) FinishPluginNotification(ctx context.Context, id, action, attempt, state string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE plugin_action_reports SET notification = ? WHERE plugin_id = ? AND action = ? AND attempt_id = ?`, state, id, action, attempt)
	return err
}
