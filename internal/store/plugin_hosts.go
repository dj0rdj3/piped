package store

import (
	"context"
	"errors"
	"strings"
)

type PluginHost struct {
	RemoteID string `json:"remote_id"`
	Host     Host   `json:"host"`
}

type PluginHostResult struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Deleted int `json:"deleted"`
}

// ReconcilePluginHosts atomically updates only this plugin/source's owned hosts.
// Present includes filtered guests, so changing a filter never deletes a host.
func (s *Store) ReconcilePluginHosts(ctx context.Context, actor Actor, plugin, source string, desired []PluginHost, present []string, createOnly bool) (PluginHostResult, error) {
	result := PluginHostResult{}
	tx, err := s.beginAuthorized(ctx, actor, ScopeHostsWrite)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actor, ScopePluginsInvoke); err != nil {
		return result, err
	}
	if err := authorize(ctx, tx, actor, ScopeHostsRead); err != nil {
		return result, err
	}
	owned, existingNames, err := pluginHostSnapshot(ctx, tx, plugin, source, createOnly)
	if err != nil {
		return result, err
	}
	for _, item := range desired {
		host := item.Host
		current, exists := owned[item.RemoteID]
		if createOnly && exists {
			continue
		}
		if createOnly && existingNames[pluginHostNameKey(host.Name)] {
			continue
		}
		if exists {
			host.ID, host.Version, host.RunAsSudo = current.ID, current.Version, current.RunAsSudo
			result.Updated++
		} else {
			result.Created++
		}
		if _, err := saveHost(ctx, tx, host, nil, nil, !exists); err != nil {
			return PluginHostResult{}, err
		}
		if !exists {
			if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_hosts(plugin_id, source, remote_id, host_id) VALUES(?, ?, ?, ?)`, plugin, source, item.RemoteID, host.ID); err != nil {
				return PluginHostResult{}, err
			}
			existingNames[pluginHostNameKey(host.Name)] = true
		}
	}
	presentIDs := make(map[string]bool, len(present))
	for _, id := range present {
		presentIDs[id] = true
	}
	for remote, host := range owned {
		if presentIDs[remote] {
			continue
		}
		if err := deleteHost(ctx, tx, host.ID, host.Version); err != nil {
			return PluginHostResult{}, err
		}
		result.Deleted++
	}
	return result, tx.Commit()
}

// Host uniqueness folds ASCII case only, consistently across supported databases.
func pluginHostNameKey(name string) string {
	return strings.Map(func(character rune) rune {
		if character >= 'A' && character <= 'Z' {
			return character + ('a' - 'A')
		}
		return character
	}, name)
}

// MatchPluginHosts returns ordered matches without changing hosts or ownership.
func (s *Store) MatchPluginHosts(ctx context.Context, actor Actor, plugin, source string, candidates []PluginHost) ([]bool, error) {
	tx, err := s.beginAuthorized(ctx, actor, ScopeHostsRead)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actor, ScopePluginsInvoke); err != nil {
		return nil, err
	}
	owned, names, err := pluginHostSnapshot(ctx, tx, plugin, source, true)
	if err != nil {
		return nil, err
	}
	matches := make([]bool, len(candidates))
	for index, candidate := range candidates {
		_, exists := owned[candidate.RemoteID]
		matches[index] = exists || names[pluginHostNameKey(candidate.Host.Name)]
	}
	return matches, tx.Commit()
}

func pluginHostSnapshot(ctx context.Context, tx *authorizedTransaction, plugin, source string, withNames bool) (map[string]Host, map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.remote_id, h.id, h.version, h.run_as_sudo
		FROM plugin_hosts p JOIN hosts h ON h.id = p.host_id
		WHERE p.plugin_id = ? AND p.source = ?`, plugin, source)
	if err != nil {
		return nil, nil, err
	}
	owned := map[string]Host{}
	for rows.Next() {
		var remote string
		var host Host
		if err := rows.Scan(&remote, &host.ID, &host.Version, &host.RunAsSudo); err != nil {
			_ = rows.Close()
			return nil, nil, err
		}
		owned[remote] = host
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, nil, err
	}
	existingNames := map[string]bool{}
	if withNames {
		names, err := tx.queryStrings(ctx, `SELECT name FROM hosts`)
		if err != nil {
			return nil, nil, err
		}
		for _, name := range names {
			existingNames[pluginHostNameKey(name)] = true
		}
	}
	return owned, existingNames, nil
}
