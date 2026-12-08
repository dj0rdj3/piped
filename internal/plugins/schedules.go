package plugins

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"piped/internal/store"
)

func (m *Manager) scheduleCall(ctx context.Context, call *invocation, method string, input json.RawMessage) (store.PluginSchedule, error) {
	if m.config.Store == nil {
		return store.PluginSchedule{}, store.ErrForbidden
	}
	if method == "schedule.get" {
		var empty struct{}
		if err := decode(input, &empty); err != nil {
			return store.PluginSchedule{}, err
		}
		return m.config.Store.PluginSchedule(ctx, call.actor, call.entry.optionsID(""))
	}
	var value store.PluginSchedule
	if decode(input, &value) != nil || call.entry.Manifest.ConfigurationSync != "" && value.Action != call.entry.Manifest.ConfigurationSync || !slices.Contains(call.entry.Manifest.Actions, value.Action) || value.IntervalMinutes < 1 || value.IntervalMinutes > 1440 || value.Version < 0 {
		return store.PluginSchedule{}, store.ErrForbidden
	}

	return m.config.Store.SavePluginSchedule(ctx, call.actor, call.entry.optionsID(""), call.entry.approvalFingerprint(), value, scheduleScopes(call.entry.Manifest.Capabilities))
}

// StartScheduler must follow acquisition of the application's execution ownership.
func (m *Manager) StartScheduler() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started || m.closed || m.config.Store == nil {
		return
	}
	m.started = true
	m.workers.Add(1)
	go func() {
		defer m.workers.Done()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		m.scheduleLoop(ticker.C, time.Now)
	}()
}

func (m *Manager) scheduleLoop(ticks <-chan time.Time, clock func() time.Time) {
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticks:
			// Long batches can delay receipt; an old tick is not the current slot.
			m.runSchedules(clock())
		}
	}
}

func (m *Manager) runSchedules(now time.Time) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	packages := []Package{}
	for _, e := range m.entries {
		if (e.Enabled && !e.defaultRemoved && e.active == 0 || e.ConfigurationID == "" && e.Manifest.ConfigurationSync != "" && e.compiled != nil) && slices.Contains(e.Manifest.Capabilities, "schedule:write") {
			value := e.packageSnapshot()
			if e.defaultRemoved {
				value.Enabled = false
			}
			packages = append(packages, value)
		}
	}
	m.mu.Unlock()
	for _, p := range packages {
		if p.Manifest.ConfigurationSync != "" && p.ConfigurationID != "" {
			continue
		}
		ctx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
		actor, err := m.config.Store.ClaimPluginSchedule(ctx, p.optionsID(""), p.approvalFingerprint(), now)
		cancel()
		if err != nil || actor.Schedule().Configuration == "" {
			continue
		}
		if p.Manifest.ConfigurationSync == "" {
			m.runScheduledConfiguration(actor, p, false)
			continue
		}
		members := []Package{}
		for _, member := range packages {
			if member.Manifest.ID == p.Manifest.ID && member.Enabled {
				members = append(members, member)
			}
		}
		runWorkers(len(members), 4, func(index int) { m.runScheduledConfiguration(actor, members[index], true) })
	}
}

// Scheduled actions consume mutable plugin files as privileged configuration.
// Manual writers must own the same delegated scopes as the scheduled action.
func scheduleScopes(capabilities []string) []string {
	scopes := []string{store.ScopePluginsInvoke}
	for _, capability := range capabilities {
		switch capability {
		case "hosts:read", "hosts:write", "credentials:read":
			scopes = append(scopes, capability)
		case "notifications:send":
			scopes = append(scopes, store.ScopeNotificationsRead, store.ScopeNotificationsWrite)
		case "secrets:read":
			scopes = append(scopes, store.ScopePluginsSecrets)
		}
	}
	return scopes
}

func (m *Manager) authorizeStorage(ctx context.Context, call *invocation, write bool) error {
	if err := m.config.Authorize(ctx, call.actor, store.ScopePluginsInvoke); err != nil {
		return err
	}
	if !write || !slices.Contains(call.entry.Manifest.Capabilities, "schedule:write") {
		return nil
	}
	if call.actor.Schedule().Configuration == "" {
		if err := m.config.Authorize(ctx, call.actor, store.ScopePluginsWrite); err != nil {
			return err
		}
	}
	for _, scope := range scheduleScopes(call.entry.Manifest.Capabilities) {
		if err := m.config.Authorize(ctx, call.actor, scope); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) runScheduledConfiguration(actor store.Actor, p Package, requireConnection bool) {
	ctx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
	defer cancel()
	if requireConnection {
		values, err := m.config.Store.PluginSecretsSnapshot(ctx, actor, p.id(), -1)
		if err != nil {
			return
		}
		names := make([]string, 0, len(values))
		for name := range values {
			names = append(names, name)
		}
		clearConnectionValues(values)
		if !connectionConfigured(p.Manifest.Connections, names) {
			return
		}
	}
	_, _ = m.Invoke(ctx, actor, p.id(), actor.Schedule().Action, json.RawMessage(`{}`))
}
