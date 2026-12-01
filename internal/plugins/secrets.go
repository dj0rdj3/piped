package plugins

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"piped/internal/problem"
	"piped/internal/store"
)

type SecretChange struct {
	Name   string  `json:"name"`
	Value  *string `json:"value,omitempty"`
	Remove bool    `json:"remove,omitempty"`
}

func secretPurpose(plugin, name string) string { return "plugin:" + plugin + ":secret:" + name }

func (m *Manager) secretEntry(ctx context.Context, actor store.Actor, id, scope string) (*entry, error) {
	if err := m.config.Authorize(ctx, actor, scope); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.find(id)
	if e == nil || !e.Enabled || m.closed || m.config.Store == nil || m.config.Vault == nil {
		return nil, problem.New(problem.Missing, "plugin secrets unavailable")
	}
	return e, nil
}

func (m *Manager) SecretMetadata(ctx context.Context, actor store.Actor, id string) (store.PluginSecrets, error) {
	if _, err := m.secretEntry(ctx, actor, id, store.ScopePluginsRead); err != nil {
		return store.PluginSecrets{}, err
	}
	return m.config.Store.PluginSecretMetadata(ctx, actor, id)
}

func (m *Manager) SaveSecrets(ctx context.Context, actor store.Actor, id string, version int64, changes []SecretChange) (store.PluginSecrets, error) {
	e, err := m.secretEntry(ctx, actor, id, store.ScopePluginsWrite)
	if err != nil {
		return store.PluginSecrets{}, err
	}
	if version < 0 || len(changes) > 32 {
		return store.PluginSecrets{}, problem.New(problem.Invalid, "invalid plugin secret changes")
	}
	encrypted := make([]store.PluginSecretChange, 0, len(changes))
	seen := map[string]bool{}
	for _, change := range changes {
		declared := slices.Contains(e.Manifest.Secrets, change.Name)
		retiredRemoval := change.Remove && identifier.MatchString(change.Name)
		if !declared && !retiredRemoval || seen[change.Name] || change.Remove && change.Value != nil {
			return store.PluginSecrets{}, problem.New(problem.Invalid, "use unique declared plugin secret names")
		}
		seen[change.Name] = true
		if !change.Remove && change.Value == nil {
			continue
		}
		var ciphertext []byte
		if change.Value != nil {
			value := []byte(*change.Value)
			if len(value) < 1 || len(value) > 4096 || !utf8.Valid(value) || strings.ContainsRune(*change.Value, 0) {
				clear(value)
				return store.PluginSecrets{}, problem.New(problem.Invalid, "plugin secret values must be 1-4096 UTF-8 bytes without NUL")
			}
			ciphertext = m.config.Vault.Seal(secretPurpose(id, change.Name), value)
			clear(value)
		}
		encrypted = append(encrypted, store.PluginSecretChange{Name: change.Name, Ciphertext: ciphertext})
	}
	return m.config.Store.SavePluginSecrets(ctx, actor, id, version, encrypted)
}

func (m *Manager) readSecret(ctx context.Context, call *invocation, input json.RawMessage) ([]byte, error) {
	var request struct {
		Name string `json:"name"`
	}
	if err := decode(input, &request); err != nil {
		return nil, err
	}
	if !slices.Contains(call.entry.Manifest.Secrets, request.Name) || m.config.Store == nil || m.config.Vault == nil {
		return nil, store.ErrForbidden
	}
	ciphertext, err := m.config.Store.PluginSecret(ctx, call.actor, call.entry.Manifest.ID, request.Name)
	if err != nil {
		return nil, err
	}
	return m.config.Vault.Open(secretPurpose(call.entry.Manifest.ID, request.Name), ciphertext)
}
