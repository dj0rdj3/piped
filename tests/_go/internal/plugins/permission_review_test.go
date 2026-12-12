package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"piped/internal/auth"
	"piped/internal/store"
)

func TestManualArchiveReplacementRequiresExplicitPermissionRenewal(t *testing.T) {
	mft := manifest()
	mft.Capabilities = []string{"schedule:write", "notifications:send"}
	mft.Reports = []string{"echo"}
	m, db, actor, _ := secretFixture(t, mft)
	ctx := context.Background()
	oldApproval := strings.Repeat("1", 64)
	currentApproval := m.entries[0].SHA256
	target, err := db.SaveNotificationTarget(ctx, actor, store.NotificationTarget{ID: "ops", Name: "Ops", Type: "webhook", Method: "POST", ContentType: "text/plain", Enabled: true, Endpoint: &store.NotificationEndpoint{URL: "https://hook.test"}}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	schedule, err := db.SavePluginSchedule(ctx, actor, "fixture", oldApproval, store.PluginSchedule{Action: "echo", Enabled: true, IntervalMinutes: 15}, []string{store.ScopePluginsInvoke, store.ScopeNotificationsRead, store.ScopeNotificationsWrite})
	if err != nil {
		t.Fatal(err)
	}
	options := store.PluginReportOptions{Action: "echo", TargetID: target.ID, TargetVersion: target.Version}
	report, err := db.SavePluginReport(ctx, actor, "fixture", oldApproval, options)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		value, err := m.ActionStatus(ctx, actor, "fixture", "echo")
		if err != nil || value.ReviewRequired != want {
			t.Fatalf("review required=%v: %+v %v", want, value, err)
		}
		encoded, _ := json.Marshal(value)
		if bytes.Contains(encoded, []byte(oldApproval)) || bytes.Contains(encoded, []byte(currentApproval)) {
			t.Fatal("private approval metadata escaped into reports")
		}
	}
	check(true)
	key, raw, err := auth.NewUserAPIKey(actor.User, "restricted review", []string{store.ScopePluginsInvoke, store.ScopePluginsWrite}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	hash := auth.TokenHash(raw)
	if err := db.CreateUserAPIKey(ctx, actor, key, hash); err != nil {
		t.Fatal(err)
	}
	limited, err := db.ResolveAPIKey(ctx, hash, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	options.Version = report.Version
	input, _ := json.Marshal(options)
	call := &invocation{entry: m.entries[0], actor: limited}
	if _, err := m.reportCall(ctx, call, "actions.configure", input); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("restricted key renewed notification authority", err)
	}
	check(true)
	call.actor = actor
	if _, err := m.reportCall(ctx, call, "actions.configure", input); err != nil {
		t.Fatal(err)
	}
	check(true) // The schedule still belongs to the previous archive.
	encoded, _ := json.Marshal(schedule)
	if bytes.Contains(encoded, []byte(oldApproval)) {
		t.Fatal("private schedule approval escaped into the SDK")
	}
	if _, err := m.scheduleCall(ctx, call, "schedule.set", encoded); err != nil {
		t.Fatal(err)
	}
	check(false)
	saved, err := db.PluginSchedule(ctx, actor, "fixture")
	if err != nil || !saved.Enabled || saved.IntervalMinutes != 15 || saved.Approval != currentApproval {
		t.Fatal("renewal changed saved schedule options", saved, err)
	}
	if _, err := m.reportCall(ctx, call, "actions.configure", input); err == nil {
		t.Fatal("stale notification options renewed permissions")
	}
}

func TestOfficialApprovalLineageAndDisabledDelegationsNeedNoRenewal(t *testing.T) {
	mft := manifest()
	mft.Capabilities = []string{"schedule:write"}
	mft.Reports = []string{"echo"}
	m, db, actor, _ := secretFixture(t, mft)
	ctx := context.Background()
	origin := strings.Repeat("2", 64)
	m.entries[0].approvalSHA256 = origin
	schedule, err := db.SavePluginSchedule(ctx, actor, "fixture", origin, store.PluginSchedule{Action: "echo", Enabled: true, IntervalMinutes: 10}, []string{store.ScopePluginsInvoke})
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false} {
		if !enabled {
			schedule.Enabled = false
			if _, err := db.SavePluginSchedule(ctx, actor, "fixture", "old", schedule, []string{store.ScopePluginsInvoke}); err != nil {
				t.Fatal(err)
			}
		}
		value, err := m.ActionStatus(ctx, actor, "fixture", "echo")
		if err != nil || value.ReviewRequired {
			t.Fatal("valid official lineage or disabled schedule requested renewal", value, err)
		}
	}
}

type failedReviewSchedule struct{ Repository }

func (failedReviewSchedule) PluginSchedule(context.Context, store.Actor, string) (store.PluginSchedule, error) {
	return store.PluginSchedule{}, errors.New("schedule unavailable")
}

func TestPermissionReviewDoesNotClaimSuccessWhenScheduleReadFails(t *testing.T) {
	mft := manifest()
	mft.Capabilities = []string{"schedule:write"}
	mft.Reports = []string{"echo"}
	m, _, actor, _ := secretFixture(t, mft)
	m.config.Store = failedReviewSchedule{m.config.Store}
	if _, err := m.ActionStatus(context.Background(), actor, "fixture", "echo"); err == nil {
		t.Fatal("unavailable schedule appeared reviewed")
	}
}

type failedReviewReport struct {
	Repository
	failure error
	read    bool
}

func (repository *failedReviewReport) PluginReport(context.Context, store.Actor, string, string, string) (store.PluginActionReport, error) {
	repository.read = true
	return store.PluginActionReport{}, repository.failure
}

func TestPermissionReviewDoesNotClaimSuccessWhenReportReadFails(t *testing.T) {
	mft := manifest()
	mft.Reports = []string{"echo"}
	m, _, actor, _ := secretFixture(t, mft)
	repository := &failedReviewReport{Repository: m.config.Store, failure: errors.New("report unavailable")}
	m.config.Store = repository
	value, err := m.ActionStatus(context.Background(), actor, "fixture", "echo")
	if !repository.read || !errors.Is(err, repository.failure) || value != (store.PluginActionReport{}) {
		t.Fatalf("unavailable report appeared reviewed: %+v %v (read=%v)", value, err, repository.read)
	}
}
