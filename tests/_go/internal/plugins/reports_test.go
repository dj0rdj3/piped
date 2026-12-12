package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"piped/tests/testidentity"
	"strings"
	"sync"
	"testing"
	"time"

	"piped/internal/store"
)

func TestTrackedActionsRecordFailuresAndDeliverOutsideWASI(t *testing.T) {
	mft := manifest()
	mft.Actions = append(mft.Actions, "rejected")
	mft.Reports = []string{"echo", "rejected", "error", "malformed", "loop"}
	mft.Capabilities = []string{"notifications:send"}
	m, db, actor, _ := secretFixture(t, mft)
	ctx := context.Background()
	target, err := db.SaveNotificationTarget(ctx, actor, store.NotificationTarget{ID: "target", Name: "Ops", Type: "webhook", Method: "POST", ContentType: "text/plain", Enabled: true, Endpoint: &store.NotificationEndpoint{URL: "https://hook.test"}}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := &invocation{entry: m.entries[0], actor: actor}
	data, err := m.reportCall(ctx, call, "notifications.list", json.RawMessage(`{}`))
	encoded, _ := json.Marshal(data)
	if err != nil || string(encoded) != `[{"id":"target","name":"Ops","enabled":true,"version":1}]` {
		t.Fatal(string(encoded), err)
	}
	var lock sync.Mutex
	deliveries := 0
	delivered := make(chan struct{}, 8)
	m.config.Notify = func(ctx context.Context, selected store.NotificationTarget, plugin, action string) error {
		if selected.ID != "target" || plugin != "Fixture" || (action != "error" && action != "malformed" && action != "loop" && action != "rejected") {
			t.Error("wrong admitted delivery", selected.ID, plugin, action)
		}
		lock.Lock()
		deliveries++
		lock.Unlock()
		delivered <- struct{}{}
		if action == "malformed" {
			return errors.New("private transport detail")
		}
		return nil
	}
	for _, action := range mft.Reports {
		options, _ := json.Marshal(store.PluginReportOptions{Action: action, TargetID: target.ID, TargetVersion: target.Version})
		if _, err := m.reportCall(ctx, call, "actions.configure", options); err != nil {
			t.Fatal(err)
		}
		result, err := m.Invoke(ctx, actor, "fixture", action, json.RawMessage(`{}`))
		if action == "echo" && (err != nil || result.Error != "") {
			t.Fatal(result, err)
		}
		if action == "rejected" && (err != nil || result.Error == "") {
			t.Fatal(result, err)
		}
		if action == "error" || action == "malformed" || action == "loop" {
			if err == nil {
				t.Fatal("sandbox failure accepted")
			}
		}
		report, readErr := m.ActionStatus(ctx, actor, "fixture", action)
		if readErr != nil || report.StartedAt == 0 || report.FinishedAt == 0 {
			t.Fatal(report, readErr)
		}
		if action == "echo" {
			if report.State != "succeeded" || report.Notification != "not-needed" {
				t.Fatal(report)
			}
			continue
		}
		select {
		case <-delivered:
		case <-time.After(time.Second):
			t.Fatal("failure notification not attempted")
		}
		deadline := time.Now().Add(time.Second)
		for report.Notification == "pending" && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
			report, _ = m.ActionStatus(ctx, actor, "fixture", action)
		}
		expected := "sent"
		if action == "malformed" {
			expected = "failed"
		}
		if report.State != "failed" || report.Notification != expected {
			t.Fatal(report)
		}
	}
	lock.Lock()
	count := deliveries
	lock.Unlock()
	if count != 4 {
		t.Fatal("duplicate delivery", count)
	}
	// A different runtime never claims a crashed attempt completed or replays it.
	_, err = db.BeginPluginReport(ctx, actor, "fixture", "fixture", m.entries[0].SHA256, "echo", "old-runtime", "crashed")
	if err != nil {
		t.Fatal(err)
	}
	report, err := m.ActionStatus(ctx, actor, "fixture", "echo")
	if err != nil || report.State != "interrupted" {
		t.Fatal(report, err)
	}
	_ = db.FinishPluginReport(ctx, "fixture", "echo", "crashed", "failed", "pending")
	report, _ = m.ActionStatus(ctx, actor, "fixture", "echo")
	if report.Notification != "unknown" {
		t.Fatal(report)
	}
	for _, body := range []string{`invalid`, `{"action":"unknown"}`} {
		if _, err := m.reportCall(ctx, call, "actions.status", json.RawMessage(body)); err == nil {
			t.Fatal("invalid action report read", body)
		}
	}
	if _, err := m.reportCall(ctx, call, "notifications.list", json.RawMessage(`{"endpoint":"private"}`)); err == nil {
		t.Fatal("unexpected fields accepted")
	}
	m.config.Store = nil
	if _, err := m.reportCall(ctx, call, "actions.status", json.RawMessage(`{"action":"echo"}`)); err == nil {
		t.Fatal("missing store allowed")
	}
}

func TestReportManifestRestrictions(t *testing.T) {
	for _, change := range []func(*Manifest){
		func(m *Manifest) { m.Reports = []string{"missing"} },
		func(m *Manifest) { m.Reports = []string{"echo", "echo"} },
		func(m *Manifest) {
			m.Views[0].Components = []Component{{ID: "status", Type: "action-status", Label: "Status", Action: "echo"}}
		},
	} {
		value := manifest()
		change(&value)
		if value.validate() == nil {
			t.Fatal("invalid report accepted", value)
		}
	}
	value := manifest()
	value.Reports = []string{"echo"}
	value.Views[0].Components = []Component{{ID: "status", Type: "action-status", Label: "Status", Action: "echo"}}
	if err := value.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestReportDeliveryLimitsCancellationAndAvailability(t *testing.T) {
	mft := manifest()
	mft.Reports = []string{"echo"}
	m, db, actor, _ := secretFixture(t, mft)
	ctx := context.Background()
	e := m.entries[0]
	begin := func(attempt string) {
		t.Helper()
		if _, err := db.BeginPluginReport(ctx, actor, "fixture", "fixture", e.SHA256, "echo", m.runtimeID, attempt); err != nil {
			t.Fatal(err)
		}
	}
	target := &store.NotificationTarget{ID: "target"}
	begin("interrupted")
	if err := m.completeReport(e, "echo", "interrupted", target, true, true, notificationContext{job: "Fixture", host: "error"}); err != nil {
		t.Fatal(err)
	}
	report, _ := m.ActionStatus(ctx, actor, "fixture", "echo")
	if report.State != "interrupted" || report.Notification != "skipped" {
		t.Fatal(report)
	}
	for i := 0; i < 4; i++ {
		m.notificationSlots <- struct{}{}
	}
	begin("saturated")
	if err := m.completeReport(e, "echo", "saturated", target, true, false, notificationContext{job: "Fixture", host: "error"}); err != nil {
		t.Fatal(err)
	}
	report, _ = m.ActionStatus(ctx, actor, "fixture", "echo")
	if report.Notification != "failed" {
		t.Fatal(report)
	}
	for i := 0; i < 4; i++ {
		<-m.notificationSlots
	}
	wait := func(expected string) {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			value, _ := m.ActionStatus(ctx, actor, "fixture", "echo")
			if value.Notification == expected {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("delivery state did not settle", expected)
	}
	begin("missing-delivery-service")
	if err := m.completeReport(e, "echo", "missing-delivery-service", target, true, false, notificationContext{job: "Fixture", host: "error"}); err != nil {
		t.Fatal(err)
	}
	wait("failed")
	begin("canceled-delivery")
	m.config.Notify = func(ctx context.Context, _ store.NotificationTarget, _, _ string) error {
		m.cancel()
		return context.Canceled
	}
	if err := m.completeReport(e, "echo", "canceled-delivery", target, true, false, notificationContext{job: "Fixture", host: "error"}); err != nil {
		t.Fatal(err)
	}
	wait("unknown")
	begin("closed")
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	if err := m.completeReport(e, "echo", "closed", target, true, false, notificationContext{job: "Fixture", host: "error"}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.closed = false
	m.mu.Unlock()
	if _, err := m.ActionStatus(ctx, actor, "fixture", "unknown"); err == nil {
		t.Fatal("undeclared report allowed")
	}
	if _, err := m.reportCall(ctx, &invocation{entry: e, actor: actor}, "actions.status", json.RawMessage(`{"action":"echo"}`)); err != nil {
		t.Fatal(err)
	}
	m.config.Authorize = func(context.Context, store.Actor, string) error { return store.ErrForbidden }
	if _, err := m.ActionStatus(ctx, actor, "fixture", "echo"); !errors.Is(err, store.ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := m.reportCall(ctx, &invocation{entry: e, actor: actor}, "actions.configure", json.RawMessage(`{"action":"echo"}`)); !errors.Is(err, store.ErrForbidden) {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.completeReport(e, "echo", "closed", nil, true, false, notificationContext{job: "Fixture", host: "error"}); err == nil {
		t.Fatal("completion storage failure swallowed")
	}
}

func TestTrackedActionAdmissionFailsClosedWithoutStorageOrFreshAuthority(t *testing.T) {
	mft := manifest()
	mft.Reports = []string{"echo"}
	m, db, actor, _ := secretFixture(t, mft)
	if err := db.DeleteSession(context.Background(), actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	// A transport's stale authorization result cannot bypass the store transaction.
	m.config.Authorize = func(context.Context, store.Actor, string) error { return nil }
	if _, err := m.Invoke(context.Background(), actor, "fixture", "echo", json.RawMessage(`{}`)); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal(err)
	}
	m.config.Store = nil
	if _, err := m.Invoke(context.Background(), actor, "fixture", "echo", json.RawMessage(`{}`)); !errors.Is(err, store.ErrForbidden) {
		t.Fatal(err)
	}
}

func TestReportStorageFailureCannotReturnSuccess(t *testing.T) {
	mft := manifest()
	mft.Reports = []string{"echo"}
	m, db, actor, _ := secretFixture(t, mft)
	checks := 0
	m.config.Authorize = func(context.Context, store.Actor, string) error {
		checks++
		if checks == 2 {
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return nil
	}
	result, err := m.Invoke(context.Background(), actor, "fixture", "echo", json.RawMessage(`{}`))
	if err == nil || checks != 2 || string(result.Data["input"]) != "{}" {
		t.Fatal("successful guest execution concealed failed status persistence", result, checks, err)
	}
}

func TestNotificationPersistenceFailureIsDetectedAfterDelivery(t *testing.T) {
	var diagnostics bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&diagnostics, nil)))
	defer slog.SetDefault(original)
	mft := manifest()
	mft.Reports = []string{"echo"}
	m, db, actor, _ := secretFixture(t, mft)
	ctx := context.Background()
	e := m.entries[0]
	if _, err := db.BeginPluginReport(ctx, actor, "fixture", "fixture", e.SHA256, "echo", m.runtimeID, "attempt"); err != nil {
		t.Fatal(err)
	}
	m.config.Notify = func(context.Context, store.NotificationTarget, string, string) error { return db.Close() }
	if err := m.completeReport(e, "echo", "attempt", &store.NotificationTarget{ID: "target"}, true, false, notificationContext{job: "Fixture", host: "error"}); err != nil {
		t.Fatal(err)
	}
	// Close joins the bounded worker, including its failed persistence diagnostic.
	m.Close()
	if !strings.Contains(diagnostics.String(), "plugin notification outcome could not be recorded") {
		t.Fatal("failed delivery persistence was not diagnosed", diagnostics.String())
	}
}

func TestReportContextOnlyDisclosesValidatedAdmittedOrigin(t *testing.T) {
	ctx := context.Background()
	mft := connectionManifest()
	mft.Reports = []string{"echo"}
	mft.ReportContext = map[string]ReportContext{"echo": {Job: "Proxmox sync", Connection: "provider"}}
	m, db, actor, _ := secretFixture(t, mft)
	e := m.entries[0]
	if labels := m.notificationContext(e, "other", nil); labels.job != "Fixture" || labels.host != "other" {
		t.Fatal(labels)
	}
	e.Manifest.Connections = append([]Connection{{ID: "unrelated"}}, e.Manifest.Connections...)
	for _, address := range []string{"https://pve.test:8006/", "https://user:private@pve.test", "https://pve.test/?secret=private", "https://pve.test/path", "http://pve.test", ""} {
		values := map[string][]byte{}
		if address != "" {
			values["address"] = m.config.Vault.Seal(secretPurpose("fixture", "address"), []byte(address))
		}
		labels := m.notificationContext(e, "echo", values)
		expected := "Unconfigured endpoint"
		if address == "https://pve.test:8006/" {
			expected = "https://pve.test:8006"
		}
		if labels.job != "Proxmox sync" || labels.host != expected {
			t.Fatal("private address disclosed", labels)
		}
	}
	// Even a corrupt in-memory declaration must not select another connection.
	e.Manifest.ReportContext["echo"] = ReportContext{Job: "Proxmox sync", Connection: "other"}
	if labels := m.notificationContext(e, "echo", nil); labels.host != "Unconfigured endpoint" {
		t.Fatal(labels)
	}
	e.Manifest.ReportContext = mft.ReportContext
	e.Manifest.ReportContext["echo"] = ReportContext{Job: "Proxmox sync", Connection: "provider"}
	value := "https://original.test:8006/"
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "address", Value: &value}}); err != nil {
		t.Fatal(err)
	}
	result, err := m.Invoke(ctx, actor, "fixture", "echo", json.RawMessage(`{}`))
	if err != nil || result.Error != "" {
		t.Fatal(result, err)
	}
	// Snapshot denial must still leave a truthful failed action report.
	m.config.Authorize = func(context.Context, store.Actor, string) error { return nil }
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Invoke(ctx, actor, "fixture", "echo", json.RawMessage(`{}`)); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal(err)
	}
	m.config.Vault = nil
	// Fresh admission first, then reject missing decryption authority.
	if err := db.CreateSession(ctx, testidentity.Account(t, db, actor.User), "plugin-session", time.Now().Unix(), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Invoke(ctx, actor, "fixture", "echo", json.RawMessage(`{}`)); !errors.Is(err, store.ErrForbidden) {
		t.Fatal(err)
	}
}

func TestReportContextManifestReferencesTrackedActionAndDeclaredConnection(t *testing.T) {
	for _, declaration := range []map[string]ReportContext{
		{"missing": {Job: "Sync", Connection: "provider"}},
		{"echo": {Job: "", Connection: "provider"}},
		{"echo": {Job: "bad\nlabel", Connection: "provider"}},
		{"echo": {Job: "Sync", Connection: "missing"}},
	} {
		mft := connectionManifest()
		mft.Reports = []string{"echo"}
		mft.ReportContext = declaration
		if mft.validate() == nil {
			t.Fatal("invalid report context accepted", declaration)
		}
	}
}

func TestReportConnectionSnapshotRequiresSecretAuthority(t *testing.T) {
	ctx := context.Background()
	mft := connectionManifest()
	mft.Reports = []string{"echo"}
	mft.ReportContext = map[string]ReportContext{"echo": {Job: "Proxmox sync", Connection: "provider"}}
	m, db, actor, _ := secretFixture(t, mft)
	key := store.APIKey{ID: "report-key", UserID: actor.ID, Name: "Invoke only", Scopes: []string{store.ScopePluginsInvoke}, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := store.CreateLocalAPIKey(ctx, db, testidentity.Account(t, db, actor.User), key, "report-hash"); err != nil {
		t.Fatal(err)
	}
	caller, err := db.ResolveAPIKey(ctx, "report-hash", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Invoke(ctx, caller, "fixture", "echo", json.RawMessage(`{}`)); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("snapshot bypassed secret authority", err)
	}
	if report, err := m.ActionStatus(ctx, actor, "fixture", "echo"); err != nil || report.State != "failed" {
		t.Fatal(report, err)
	}
}
