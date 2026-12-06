package plugins

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"piped/internal/problem"
	"piped/internal/store"
)

// TestConnection keeps form drafts in host memory, outside the guest request and
// durable state. The declared action can use only the bounded HTTPS broker.
func (m *Manager) TestConnection(ctx context.Context, actor store.Actor, id string, version int64, changes []SecretChange) error {
	e, err := m.secretEntry(ctx, actor, id, store.ScopePluginsSecrets)
	if err != nil {
		return err
	}
	if e.Manifest.ConnectionTest == "" {
		return problem.New(problem.Missing, "plugin connection test is unavailable")
	}
	values, err := m.connectionValues(ctx, actor, e, version, changes)
	if err != nil {
		return err
	}
	defer clearConnectionValues(values)
	result, err := m.invoke(ctx, actor, id, e.Manifest.ConnectionTest, json.RawMessage(`{}`), values)
	if err != nil {
		return err
	}
	if result.Error != "" {
		return problem.New(problem.Invalid, "connection test failed; check the address, TLS settings, token, and read permissions")
	}
	return nil
}

func clearConnectionValues(values map[string][]byte) {
	for _, value := range values {
		clear(value)
	}
}

func (m *Manager) connectionValues(ctx context.Context, actor store.Actor, e *entry, version int64, changes []SecretChange) (values map[string][]byte, resultErr error) {
	if version < 0 || len(changes) > 16 || actor.SchedulePlugin != "" {
		return nil, problem.New(problem.Invalid, "invalid connection values")
	}
	names := map[string]bool{}
	for _, connection := range e.Manifest.Connections {
		names[connection.OriginSecret] = true
		names[connection.AuthorizationSecret] = true
		if connection.AuthorizationUsernameSecret != "" {
			names[connection.AuthorizationUsernameSecret] = true
		}
	}
	if len(e.Manifest.Connections) == 0 {
		if len(changes) != 0 {
			return nil, problem.New(problem.Invalid, "no connection values are declared")
		}
		return map[string][]byte{}, nil
	}
	values, err := m.config.Store.PluginSecretsSnapshot(ctx, actor, e.id(), version)
	if err != nil {
		return nil, err
	}
	defer func(snapshot map[string][]byte) {
		if resultErr != nil {
			clearConnectionValues(snapshot)
		}
	}(values)
	seen := map[string]bool{}
	for _, change := range changes {
		if !names[change.Name] || seen[change.Name] || change.Remove && change.Value != nil {
			return nil, problem.New(problem.Invalid, "use unique declared connection secret names")
		}
		seen[change.Name] = true
		if change.Remove {
			clear(values[change.Name])
			delete(values, change.Name)
		} else if change.Value != nil {
			value := []byte(*change.Value)
			if len(value) < 1 || len(value) > 4096 || !utf8.Valid(value) || strings.ContainsRune(*change.Value, 0) {
				clear(value)
				return nil, problem.New(problem.Invalid, "connection values must be 1-4096 UTF-8 bytes without NUL")
			}
			clear(values[change.Name])
			values[change.Name] = m.config.Vault.Seal(secretPurpose(e.id(), change.Name), value)
			clear(value)
		}
	}
	return values, nil
}

// Preview runs a declared form preview with current connection drafts and only
// read capabilities. Neither the drafts nor the preview options are saved.
func (m *Manager) Preview(ctx context.Context, actor store.Actor, id, action string, input json.RawMessage, version int64, changes []SecretChange) (Result, error) {
	e, err := m.secretEntry(ctx, actor, id, store.ScopePluginsInvoke)
	if err != nil {
		return Result{}, err
	}
	if !e.Manifest.previewAction(action) {
		return Result{}, problem.New(problem.Missing, "plugin preview is unavailable")
	}
	values, err := m.connectionValues(ctx, actor, e, version, changes)
	if err != nil {
		return Result{}, err
	}
	defer clearConnectionValues(values)
	return m.invoke(ctx, actor, id, action, input, values)
}
