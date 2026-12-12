package store

import (
	"context"
	"errors"
	"fmt"
	"piped/internal/access"
	"piped/tests/testidentity"
	"strings"
	"testing"
	"time"
)

func TestPluginReportPersistsFencesAndSnapshotsNotifications(t *testing.T) {
	ctx := context.Background()
	db, actor := integrationFixture(t)
	report, err := db.PluginReport(ctx, actor, "example", "example", "sync")
	if err != nil || report.State != "never" || report.Notification != "disabled" || report.Version != 0 {
		t.Fatal(report, err)
	}
	target, err := db.SaveNotificationTarget(ctx, actor, NotificationTarget{ID: "hook", Name: "Ops", Type: "webhook", Method: "POST", Body: "$job", ContentType: "text/plain", Enabled: true, Endpoint: &NotificationEndpoint{URL: "https://hook.test"}, Secrets: []NotificationSecret{{Name: "token", Ciphertext: []byte("encrypted")}}}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	options := PluginReportOptions{Action: "sync", TargetID: target.ID, TargetVersion: target.Version}
	report, err = db.SavePluginReport(ctx, actor, "example", "hash", options)
	if err != nil || report.Version != 1 || report.TargetID != "hook" {
		t.Fatal(report, err)
	}
	if _, err := db.SavePluginReport(ctx, actor, "example", "hash", options); err == nil {
		t.Fatal("stale config overwrote target")
	}
	options.Version = report.Version
	options.TargetVersion++
	if _, err := db.SavePluginReport(ctx, actor, "example", "hash", options); !errors.Is(err, ErrNotificationChanged) {
		t.Fatal(err)
	}
	options.TargetID = "missing"
	if _, err := db.SavePluginReport(ctx, actor, "example", "hash", options); err == nil {
		t.Fatal("missing target admitted")
	}
	if err := db.DeleteNotificationTarget(ctx, actor, target.ID, target.Version); !errors.Is(err, ErrNotificationInUse) {
		t.Fatal(err)
	}
	selected, err := db.BeginPluginReport(ctx, actor, "example", "example", "hash", "sync", "runtime", "first")
	if err != nil || selected == nil || string(selected.Secrets[0].Ciphertext) != "encrypted" {
		t.Fatal(selected, err)
	}
	report, err = db.PluginReport(ctx, actor, "example", "example", "sync")
	if err != nil || report.State != "running" || report.StartedAt == 0 || report.FinishedAt != 0 {
		t.Fatal(report, err)
	}
	target.Enabled = false
	if _, err := db.SaveNotificationTarget(ctx, actor, target, false, nil); err != nil {
		t.Fatal(err)
	}
	if !selected.Enabled {
		t.Fatal("target edit changed admitted snapshot")
	}
	if err := db.FinishPluginReport(ctx, "example", "sync", "first", "failed", "pending"); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishPluginNotification(ctx, "example", "sync", "first", "sent"); err != nil {
		t.Fatal(err)
	}
	report, _ = db.PluginReport(ctx, actor, "example", "example", "sync")
	if report.State != "failed" || report.Notification != "sent" || report.FinishedAt < report.StartedAt {
		t.Fatal(report)
	}
	for _, hash := range []string{"hash", "changed-package"} {
		selected, err := db.BeginPluginReport(ctx, actor, "example", "example", hash, "sync", "runtime", "second")
		if err != nil || selected != nil {
			t.Fatal("disabled or changed package sent", selected, err)
		}
	}
	_ = db.FinishPluginReport(ctx, "example", "sync", "first", "succeeded", "disabled")
	_ = db.FinishPluginNotification(ctx, "example", "sync", "first", "sent")
	report, _ = db.PluginReport(ctx, actor, "example", "example", "sync")
	if report.State != "running" || report.Notification != "disabled" {
		t.Fatal("stale attempt overwrote newer one", report)
	}
	options.TargetID, options.TargetVersion = "", 0
	if _, err := db.SavePluginReport(ctx, actor, "example", "hash", options); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteNotificationTarget(ctx, actor, target.ID, target.Version+1); err != nil {
		t.Fatal(err)
	}
}

func TestPluginReportsRequireFreshAuthority(t *testing.T) {
	ctx := context.Background()
	db, actor := integrationFixture(t)
	for _, options := range []PluginReportOptions{{Action: "sync", Version: -1}, {Action: "sync", TargetVersion: -1}} {
		if _, err := db.SavePluginReport(ctx, actor, "example", "hash", options); !errors.Is(err, ErrForbidden) {
			t.Fatal(err)
		}
	}
	scheduled := actor
	scheduled.Identity = access.ScheduleIdentity{Configuration: "example"}
	if _, err := db.SavePluginReport(ctx, scheduled, "example", "hash", PluginReportOptions{Action: "sync"}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PluginReport(ctx, actor, "example", "example", "sync"); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	if _, err := db.SavePluginReport(ctx, actor, "example", "hash", PluginReportOptions{Action: "sync"}); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	if _, err := db.BeginPluginReport(ctx, actor, "example", "example", strings.Repeat("a", 64), "sync", "runtime", "attempt"); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
}

func TestPluginReportsStorageFailuresAreAtomic(t *testing.T) {
	ctx := context.Background()
	fresh := func(t *testing.T) atomicFixture { return newAtomicFixture(t) }
	configured := func(t *testing.T) atomicFixture {
		f := fresh(t)
		_, err := f.db.SavePluginReport(ctx, f.actor, "example", "hash", PluginReportOptions{Action: "sync", TargetID: f.target.ID, TargetVersion: f.target.Version})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	checkStorageFaultCases(t, fresh, []atomicCase{
		{"empty status", true, func(f atomicFixture) error {
			_, err := f.db.PluginReport(ctx, f.actor, "example", "example", "sync")
			return err
		}},
		{"configure", false, func(f atomicFixture) error {
			_, err := f.db.SavePluginReport(ctx, f.actor, "example", "hash", PluginReportOptions{Action: "sync", TargetID: f.target.ID, TargetVersion: f.target.Version})
			return err
		}},
		{"unconfigured start", false, func(f atomicFixture) error {
			_, err := f.db.BeginPluginReport(ctx, f.actor, "example", "example", "hash", "sync", "runtime", "attempt")
			return err
		}},
	})
	checkStorageFaultCases(t, configured, []atomicCase{
		{"status", true, func(f atomicFixture) error {
			_, err := f.db.PluginReport(ctx, f.actor, "example", "example", "sync")
			return err
		}},
		{"configured start", false, func(f atomicFixture) error {
			_, err := f.db.BeginPluginReport(ctx, f.actor, "example", "example", "hash", "sync", "runtime", "attempt")
			return err
		}},
		{"reconfigure", false, func(f atomicFixture) error {
			_, err := f.db.SavePluginReport(ctx, f.actor, "example", "hash", PluginReportOptions{Action: "sync", Version: 1})
			return err
		}},
	})
	started := func(t *testing.T) atomicFixture {
		f := configured(t)
		if _, err := f.db.BeginPluginReport(ctx, f.actor, "example", "example", "hash", "sync", "runtime", "attempt"); err != nil {
			t.Fatal(err)
		}
		return f
	}
	checkStorageFaultCases(t, started, []atomicCase{
		{"finish", false, func(f atomicFixture) error {
			return f.db.FinishPluginReport(ctx, "example", "sync", "attempt", "failed", "pending")
		}},
		{"delivery", false, func(f atomicFixture) error {
			return f.db.FinishPluginNotification(ctx, "example", "sync", "attempt", "sent")
		}},
	})
}

func TestPluginNotificationSubscriptionRequiresAllScopes(t *testing.T) {
	ctx := context.Background()
	db, actor := integrationFixture(t)
	for i, missing := range []string{ScopePluginsInvoke, ScopeNotificationsRead, ScopeNotificationsWrite} {
		scopes := []string{ScopePluginsWrite}
		for _, scope := range []string{ScopePluginsInvoke, ScopeNotificationsRead, ScopeNotificationsWrite} {
			if scope != missing {
				scopes = append(scopes, scope)
			}
		}
		id := fmt.Sprintf("key-%d", i)
		key := APIKey{ID: id, UserID: actor.ID, Name: "Restricted", Scopes: scopes, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}
		if err := CreateLocalAPIKey(ctx, db, testidentity.Account(t, db, actor.User), key, id); err != nil {
			t.Fatal(err)
		}
		restricted, err := db.ResolveAPIKey(ctx, id, time.Now().Unix())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.SavePluginReport(ctx, restricted, "example", "hash", PluginReportOptions{Action: "sync"}); !errors.Is(err, ErrForbidden) {
			t.Fatal("delegated absent scope", missing, err)
		}
	}
}

func TestNotificationSubscriptionIsPinnedToArchiveAndEnablingUser(t *testing.T) {
	ctx := context.Background()
	db, actor := integrationFixture(t)
	user, err := db.CreateUser(ctx, actor, "notification-owner", "hash")
	if err != nil {
		t.Fatal(err)
	}
	owner := actorFor(t, db, user, "owner-session")
	target, err := db.SaveNotificationTarget(ctx, actor, NotificationTarget{ID: "target", Name: "Ops", Type: "webhook", Method: "POST", ContentType: "text/plain", Enabled: true, Endpoint: &NotificationEndpoint{URL: "https://hook.test"}}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SavePluginReport(ctx, owner, "example", "approved", PluginReportOptions{Action: "sync", TargetID: target.ID, TargetVersion: target.Version}); err != nil {
		t.Fatal(err)
	}
	if target, err := db.BeginPluginReport(ctx, actor, "example", "example", "different", "sync", "runtime", "attempt"); err != nil || target != nil {
		t.Fatal("changed archive borrowed subscription", target, err)
	}
	if target, err := db.BeginPluginReport(ctx, actor, "example", "example", "approved", "sync", "runtime", "attempt"); err != nil || target == nil {
		t.Fatal("approved subscription missing", target, err)
	}
	if err := db.DeleteUser(ctx, actor, user.ID); err != nil {
		t.Fatal(err)
	}
	if target, err := db.BeginPluginReport(ctx, actor, "example", "example", "approved", "sync", "runtime", "attempt"); err != nil || target != nil {
		t.Fatal("removed owner borrowed subscription", target, err)
	}
}

func TestSharedNotificationOptionsDoNotShareExecutionOutcomes(t *testing.T) {
	ctx := context.Background()
	db, actor := integrationFixture(t)
	target, err := db.SaveNotificationTarget(ctx, actor, NotificationTarget{ID: "shared-target", Name: "Ops", Type: "webhook", Method: "POST", ContentType: "text/plain", Enabled: true, Endpoint: &NotificationEndpoint{URL: "https://hook.test"}}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SavePluginReport(ctx, actor, "package", "hash", PluginReportOptions{Action: "sync", TargetID: target.ID, TargetVersion: target.Version}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"config-a", "config-b"} {
		selected, err := db.BeginPluginReport(ctx, actor, id, "package", "hash", "sync", "runtime", id)
		if err != nil || selected == nil || selected.ID != target.ID {
			t.Fatal(selected, err)
		}
	}
	if err := db.FinishPluginReport(ctx, "config-a", "sync", "config-a", "failed", "pending"); err != nil {
		t.Fatal(err)
	}
	a, err := db.PluginReport(ctx, actor, "config-a", "package", "sync")
	if err != nil || a.State != "failed" || a.TargetID != target.ID || a.Version != 1 {
		t.Fatal(a, err)
	}
	b, err := db.PluginReport(ctx, actor, "config-b", "package", "sync")
	if err != nil || b.State != "running" || b.TargetID != target.ID {
		t.Fatal("execution outcomes crossed configurations", b, err)
	}
	checkStorageFaultCases(t, newAtomicFixture, []atomicCase{
		{"shared report read", true, func(f atomicFixture) error {
			_, err := f.db.PluginReport(ctx, f.actor, "config-empty", "package", "sync")
			return err
		}},
		{"shared report admission", false, func(f atomicFixture) error {
			_, err := f.db.BeginPluginReport(ctx, f.actor, "config-empty", "package", "hash", "sync", "runtime", "attempt")
			return err
		}},
	})
}
