package plugins

import (
	"context"
	"errors"
	"slices"
	"strings"

	"piped/internal/problem"
	"piped/internal/store"
)

func (m *Manager) loadConfigurations(ctx context.Context) error {
	if m.config.Store == nil {
		return nil
	}
	values, err := m.config.Store.LoadPluginConfigurations(ctx)
	if err != nil {
		return err
	}
	for _, value := range values {
		base := m.find(value.PluginID)
		if base == nil || !base.Manifest.Configurations || base.ConfigurationID != "" {
			continue
		}
		if value.ID == value.PluginID && value.Name == "" {
			base.removeDefault()
			continue
		}
		if !strings.HasPrefix(value.ID, "config-") || !identifier.MatchString(value.ID) || !textOK(value.Name, 100, false) || m.find(value.ID) != nil {
			return errors.New("invalid stored plugin configuration")
		}
		if _, err := m.addConfiguration(base, value); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) addConfiguration(base *entry, value store.PluginConfiguration) (*entry, error) {
	state := configurationState{ConfigurationID: value.ID, ConfigurationName: value.Name, Enabled: base.Enabled, State: base.State}
	// Quarantine belongs to one configuration, not the shared approved archive.
	if base.State == "failed" && base.compiled != nil {
		state.Enabled, state.State = true, "enabled"
	}
	e := &entry{approvedPackage: base.approvedPackage, configurationState: state}
	if err := m.openStorage(e); err != nil {
		if e.storage != nil {
			_ = e.storage.Close()
		}
		return nil, err
	}
	m.entries = append(m.entries, e)
	return e, nil
}

func (m *Manager) configurationBase(id string) (*entry, error) {
	e := m.find(id)
	if e == nil || e.ConfigurationID != "" || !e.Manifest.Configurations || !e.Enabled && (e.State != "failed" || e.compiled == nil) || m.closed || m.config.Store == nil || m.config.Vault == nil {
		return nil, problem.New(problem.Missing, "plugin configurations unavailable")
	}
	return e, nil
}

func (m *Manager) Configurations(ctx context.Context, actor store.Actor, id string) ([]Package, error) {
	if err := m.config.Authorize(ctx, actor, store.ScopePluginsRead); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	base, err := m.configurationBase(id)
	if err != nil {
		return nil, err
	}
	values := []Package{}
	for _, e := range m.entries {
		if e.Manifest.ID != base.Manifest.ID || e.defaultRemoved {
			continue
		}
		value := e.publicCopy()
		if value.ConfigurationID == "" {
			value.ConfigurationName = "Default"
		}
		metadata, err := m.config.Store.PluginSecretMetadata(ctx, actor, e.id())
		if err != nil {
			return nil, err
		}
		value.ConnectionConfigured = connectionConfigured(e.Manifest.Connections, metadata.Names)
		values = append(values, value)
	}
	return values, nil
}

func (m *Manager) CreateConfiguration(ctx context.Context, actor store.Actor, id, name string) (Package, error) {
	if err := m.config.Authorize(ctx, actor, store.ScopePluginsWrite); err != nil {
		return Package{}, err
	}
	name = strings.TrimSpace(name)
	if !textOK(name, 100, false) {
		return Package{}, problem.New(problem.Invalid, "configuration name must be 1-100 UTF-8 bytes without control characters")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	base, err := m.configurationBase(id)
	if err != nil {
		return Package{}, err
	}
	count := 0
	for _, candidate := range m.entries {
		if candidate.Manifest.ID == id && !candidate.defaultRemoved {
			count++
		}
	}
	if count >= 32 {
		return Package{}, problem.New(problem.Invalid, "use at most 32 configurations per plugin")
	}
	value := store.PluginConfiguration{ID: "config-" + reportID(), PluginID: id, Name: name}
	if m.find(value.ID) != nil {
		return Package{}, problem.New(problem.Unavailable, "configuration could not be created; try again")
	}
	e, err := m.addConfiguration(base, value)
	if err != nil {
		return Package{}, problem.New(problem.Unavailable, "configuration storage could not be initialized")
	}
	if err := m.config.Store.CreatePluginConfiguration(ctx, actor, value); err != nil {
		m.entries = m.entries[:len(m.entries)-1]
		if e.storage != nil {
			_ = e.storage.Close()
			root, _ := privateDirectory(m.config.DataDirectory)
			if root != nil {
				_ = root.Remove(e.id()) // Remove only the newly created, empty directory.
				_ = root.Close()
			}
		}
		return Package{}, err
	}
	return e.publicCopy(), nil
}

func (m *Manager) DeleteConfiguration(ctx context.Context, actor store.Actor, id, configuration string) error {
	if err := m.config.Authorize(ctx, actor, store.ScopePluginsWrite); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	base, err := m.configurationBase(id)
	if err != nil {
		return err
	}
	e := m.find(configuration)
	if e == nil || e.defaultRemoved || e.ConfigurationID == "" && e.Manifest.ConfigurationSync == "" || e.Manifest.ID != id {
		return problem.New(problem.Missing, "plugin configuration not found")
	}
	if e.active != 0 {
		return problem.New(problem.Unavailable, "plugin execution is busy")
	}
	if err := m.config.Store.DeletePluginConfiguration(ctx, actor, id, configuration, scheduleScopes(base.Manifest.Capabilities)); err != nil {
		return err
	}
	if e == base {
		e.removeDefault()
		return nil
	}
	for i, candidate := range m.entries {
		if candidate == e {
			m.entries = append(m.entries[:i], m.entries[i+1:]...)
			break
		}
	}
	if e.storage != nil {
		_ = e.storage.Close()
	}
	return nil
}

func connectionConfigured(connections []Connection, names []string) bool {
	for _, connection := range connections {
		for _, name := range []string{connection.OriginSecret, connection.AuthorizationSecret, connection.AuthorizationUsernameSecret} {
			if name != "" && !slices.Contains(names, name) {
				return false
			}
		}
	}
	return true
}

func (e *entry) removeDefault() {
	e.defaultRemoved = true
	if e.storage != nil {
		_ = e.storage.Close()
		e.storage = nil
	}
}
