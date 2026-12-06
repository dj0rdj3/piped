package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"piped/internal/problem"
)

type PluginSchedule struct {
	Action          string `json:"action"`
	IntervalMinutes int    `json:"interval_minutes"`
	Enabled         bool   `json:"enabled"`
	Version         int64  `json:"version"`
	NextRun         int64  `json:"next_run"`
}

func readPluginSchedule(ctx context.Context, tx writeTransaction, id string) (PluginSchedule, error) {
	var value PluginSchedule
	err := tx.QueryRowContext(ctx, `SELECT action, interval_minutes, enabled, version, next_run FROM plugin_schedules WHERE plugin_id = ?`, id).Scan(&value.Action, &value.IntervalMinutes, &value.Enabled, &value.Version, &value.NextRun)
	if errors.Is(err, sql.ErrNoRows) {
		return value, nil
	}
	return value, err
}

func (s *Store) PluginSchedule(ctx context.Context, actor Actor, id string) (PluginSchedule, error) {
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsInvoke)
	if err != nil {
		return PluginSchedule{}, err
	}
	defer tx.Rollback()
	return readPluginSchedule(ctx, tx, id)
}

func (s *Store) SavePluginSchedule(ctx context.Context, actor Actor, id, hash string, value PluginSchedule, scopes []string) (PluginSchedule, error) {
	if actor.SchedulePlugin != "" {
		return PluginSchedule{}, ErrForbidden
	}
	tx, err := s.beginAuthorized(ctx, actor, ScopePluginsWrite)
	if err != nil {
		return PluginSchedule{}, err
	}
	defer tx.Rollback()
	for _, scope := range scopes {
		if err := authorize(ctx, tx, actor, scope); err != nil {
			return PluginSchedule{}, err
		}
	}
	current, err := readPluginSchedule(ctx, tx, id)
	if err != nil {
		return PluginSchedule{}, err
	}
	if current.Version != value.Version {
		return PluginSchedule{}, problem.New(problem.Conflict, "plugin schedule changed; reload and try again")
	}
	value.NextRun = time.Now().Truncate(time.Minute).Add(time.Duration(value.IntervalMinutes) * time.Minute).Unix()
	if current.Version == 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO plugin_schedules(plugin_id, package_hash, action, owner_id, scopes, interval_minutes, enabled, next_run, version) VALUES(?, ?, ?, ?, ?, ?, ?, ?, 1)`, id, hash, value.Action, actor.ID, strings.Join(scopes, ","), value.IntervalMinutes, value.Enabled, value.NextRun)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE plugin_schedules SET package_hash = ?, action = ?, owner_id = ?, scopes = ?, interval_minutes = ?, enabled = ?, next_run = ?, version = version + 1 WHERE plugin_id = ?`, hash, value.Action, actor.ID, strings.Join(scopes, ","), value.IntervalMinutes, value.Enabled, value.NextRun, id)
	}
	if err != nil {
		return PluginSchedule{}, err
	}
	value.Version++
	return value, tx.Commit()
}

// ClaimPluginSchedule is internal scheduler admission, never a transport handler.
// Missed slots are skipped, and the watermark is committed before guest execution.
func (s *Store) ClaimPluginSchedule(ctx context.Context, id, hash string, now time.Time) (Actor, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Actor{}, err
	}
	defer tx.Rollback()
	actor := Actor{SchedulePlugin: id, ScheduleHash: hash}
	var next int64
	var interval int
	err = tx.QueryRowContext(ctx, `SELECT owner_id, action, version, interval_minutes, next_run FROM plugin_schedules WHERE plugin_id = ? AND package_hash = ? AND enabled = 1`, id, hash).Scan(&actor.ID, &actor.ScheduleAction, &actor.ScheduleVersion, &interval, &next)
	if errors.Is(err, sql.ErrNoRows) {
		return Actor{}, nil
	}
	if err != nil {
		return Actor{}, err
	}
	if next > now.Unix() {
		return Actor{}, nil
	}
	following := now.Truncate(time.Minute).Add(time.Duration(interval) * time.Minute).Unix()
	if _, err := tx.ExecContext(ctx, `UPDATE plugin_schedules SET next_run = ? WHERE plugin_id = ?`, following, id); err != nil {
		return Actor{}, err
	}
	if err := tx.Commit(); err != nil {
		return Actor{}, err
	}
	if now.Unix()-next >= 60 {
		return Actor{}, nil
	}
	return actor, nil
}
