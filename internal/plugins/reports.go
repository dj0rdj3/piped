package plugins

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"slices"

	"piped/internal/lifecycle"
	"piped/internal/store"
	"piped/pluginapi"
)

func reportID() string {
	value := make([]byte, 16)
	_, _ = rand.Read(value)
	return hex.EncodeToString(value)
}

func (m *Manager) ActionStatus(ctx context.Context, actor store.Actor, id, action string) (store.PluginActionReport, error) {
	if err := m.config.Authorize(ctx, actor, store.ScopePluginsInvoke); err != nil {
		return store.PluginActionReport{}, err
	}
	m.mu.Lock()
	e := m.find(id)
	allowed := e != nil && !e.defaultRemoved && slices.Contains(e.Manifest.Reports, action) && !m.closed
	m.mu.Unlock()
	if !allowed || m.config.Store == nil {
		return store.PluginActionReport{}, store.ErrForbidden
	}
	value, err := m.config.Store.PluginReport(ctx, actor, id, e.optionsID(action), action)
	if err != nil {
		return value, err
	}
	value.ReviewRequired = value.TargetID != "" && value.Approval != e.approvalFingerprint()
	if slices.Contains(e.Manifest.Capabilities, "schedule:write") {
		schedule, err := m.config.Store.PluginSchedule(ctx, actor, e.optionsID(""))
		if err != nil {
			return store.PluginActionReport{}, err
		}
		value.ReviewRequired = value.ReviewRequired || schedule.Enabled && schedule.Action == action && schedule.Approval != e.approvalFingerprint()
	}
	if value.RuntimeID != m.runtimeID {
		if value.State == "running" {
			value.State = "interrupted"
		}
		if value.Notification == "pending" {
			value.Notification = "unknown"
		}
	}
	return value, err
}

func (m *Manager) reportCall(ctx context.Context, call *invocation, method string, input json.RawMessage) (any, error) {
	if m.config.Store == nil {
		return nil, store.ErrForbidden
	}
	if method == "notifications.list" {
		var empty struct{}
		if err := decode(input, &empty); err != nil {
			return nil, err
		}
		targets, err := m.config.Store.NotificationTargets(ctx, call.actor)
		choices := []pluginapi.NotificationChoice{}
		for _, target := range targets {
			choices = append(choices, pluginapi.NotificationChoice{ID: target.ID, Name: target.Name, Enabled: target.Enabled, Version: target.Version})
		}
		return choices, err
	}
	var value store.PluginReportOptions
	if decode(input, &value) != nil || !slices.Contains(call.entry.Manifest.Reports, value.Action) {
		return nil, store.ErrForbidden
	}
	if method == "actions.status" {
		return m.ActionStatus(ctx, call.actor, call.entry.id(), value.Action)
	}
	if err := m.authorizeStorage(ctx, call, true); err != nil {
		return nil, err
	}
	return m.config.Store.SavePluginReport(ctx, call.actor, call.entry.optionsID(value.Action), call.entry.approvalFingerprint(), value)
}

func (m *Manager) completeReport(e *entry, action, attempt string, target *store.NotificationTarget, failed, interrupted bool, labels notificationContext) error {
	state, notification := "succeeded", "disabled"
	if failed {
		state = "failed"
	}
	if interrupted {
		state = "interrupted"
	}
	if target != nil {
		notification = "not-needed"
		if interrupted {
			notification = "skipped"
		}
	}
	if state == "failed" && target != nil {
		notification = "pending"
	}
	ctx, cancel := context.WithTimeout(context.Background(), lifecycle.StorageTimeout)
	err := m.config.Store.FinishPluginReport(ctx, e.id(), action, attempt, state, notification)
	cancel()
	if err != nil || notification != "pending" {
		return err
	}
	// Join delivery on shutdown and cap it independently from the WASI deadline.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	select {
	case m.notificationSlots <- struct{}{}:
	default:
		m.mu.Unlock()
		bounded, stop := context.WithTimeout(context.Background(), lifecycle.StorageTimeout)
		defer stop()
		return m.config.Store.FinishPluginNotification(bounded, e.id(), action, attempt, "failed")
	}
	m.workers.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.workers.Done()
		defer func() { <-m.notificationSlots }()
		delivery, stop := context.WithTimeout(m.ctx, lifecycle.NotificationTimeout)
		defer stop()
		outcome := "failed"
		if m.config.Notify != nil && m.config.Notify(delivery, *target, labels.job, labels.host) == nil {
			outcome = "sent"
		}
		if delivery.Err() != nil {
			outcome = "unknown"
		}
		saved, done := context.WithTimeout(context.Background(), lifecycle.StorageTimeout)
		defer done()
		if err := m.config.Store.FinishPluginNotification(saved, e.id(), action, attempt, outcome); err != nil {
			slog.Error("plugin notification outcome could not be recorded", "plugin", e.id(), "action", action)
		}
	}()
	return nil
}

// Notification labels are host-owned and captured alongside the connection
// snapshot. Only a validated HTTPS origin may leave encrypted plugin settings.
type notificationContext struct{ job, host string }

func (m *Manager) notificationContext(e *entry, action string, values map[string][]byte) notificationContext {
	context := notificationContext{job: e.Manifest.Name, host: action}
	declaration, found := e.Manifest.ReportContext[action]
	if !found {
		return context
	}
	context.job, context.host = declaration.Job, "Unconfigured endpoint"
	for _, connection := range e.Manifest.Connections {
		if connection.ID != declaration.Connection {
			continue
		}
		data, err := m.config.Vault.Open(secretPurpose(e.id(), connection.OriginSecret), values[connection.OriginSecret])
		if err != nil {
			return context
		}
		defer clear(data)
		origin, err := connectionOrigin(data)
		if err == nil {
			context.host = origin
		}
		break
	}
	return context
}
