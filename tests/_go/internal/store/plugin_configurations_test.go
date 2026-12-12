package store

import (
	"context"
	"errors"
	"fmt"
	"piped/tests/testidentity"
	"reflect"
	"testing"
	"time"
)

func TestPluginConfigurationsPreserveIndependentState(t *testing.T) {
	ctx := context.Background()
	db, actor := integrationFixture(t)
	a := PluginConfiguration{ID: "config-a", PluginID: "proxmox", Name: "Home"}
	b := PluginConfiguration{ID: "config-b", PluginID: "proxmox", Name: "Lab"}
	for _, value := range []PluginConfiguration{a, b} {
		if err := db.CreatePluginConfiguration(ctx, actor, value); err != nil {
			t.Fatal(err)
		}
		if _, err := db.SavePluginSecrets(ctx, actor, value.ID, 0, []PluginSecretChange{{Name: "token", Ciphertext: []byte(value.Name)}}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := db.SavePluginSchedule(ctx, actor, value.ID, "hash", PluginSchedule{Action: "sync", IntervalMinutes: 15, Enabled: true}, []string{ScopePluginsInvoke}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.SavePluginReport(ctx, actor, value.ID, "hash", PluginReportOptions{Action: "sync"}); err != nil {
			t.Fatal(err)
		}
	}
	values, err := db.LoadPluginConfigurations(ctx)
	if err != nil || !reflect.DeepEqual(values, []PluginConfiguration{a, b}) {
		t.Fatal(values, err)
	}
	importedA, importedB := imported("qemu/100", "home"), imported("qemu/100", "lab")
	importedB.Host.ID = "lab100"
	for i, v := range []PluginHost{importedA, importedB} {
		id := []string{a.ID, b.ID}[i]
		if result, err := db.ReconcilePluginHosts(ctx, actor, id, "same-origin-fingerprint", []PluginHost{v}, []string{"qemu/100"}, true); err != nil || result.Created != 1 {
			t.Fatal(result, err)
		}
	}
	if result, err := db.ReconcilePluginHosts(ctx, actor, a.ID, "same-origin-fingerprint", nil, nil, true); err != nil || result.Deleted != 1 {
		t.Fatal(result, err)
	}
	hosts, err := db.Hosts(ctx, actor)
	if err != nil || len(hosts) != 1 || hosts[0].Name != "lab" {
		t.Fatal("cross-configuration deletion", hosts, err)
	}
	if err := db.DeletePluginConfiguration(ctx, actor, "other", b.ID, nil); err == nil {
		t.Fatal("foreign configuration removed")
	}
	if err := db.DeletePluginConfiguration(ctx, actor, "proxmox", a.ID, []string{ScopePluginsInvoke}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeletePluginConfiguration(ctx, actor, "proxmox", a.ID, nil); err == nil {
		t.Fatal("missing configuration accepted")
	}
	metadata, err := db.PluginSecretMetadata(ctx, actor, a.ID)
	if err != nil || metadata.Version != 0 || len(metadata.Names) != 0 {
		t.Fatal(metadata, err)
	}
	schedule, err := db.PluginSchedule(ctx, actor, a.ID)
	if err != nil || schedule.Version != 0 {
		t.Fatal(schedule, err)
	}
	report, err := db.PluginReport(ctx, actor, a.ID, a.ID, "sync")
	if err != nil || report.Version != 0 {
		t.Fatal(report, err)
	}
	secret, err := db.PluginSecret(ctx, actor, b.ID, "token")
	if err != nil || string(secret) != "Lab" {
		t.Fatal("other server lost its secret", err)
	}
	if err := db.DeletePluginConfiguration(ctx, actor, "proxmox", b.ID, nil); err != nil {
		t.Fatal(err)
	}
	hosts, err = db.Hosts(ctx, actor)
	if err != nil || len(hosts) != 1 || hosts[0].Name != "lab" {
		t.Fatal("configuration removal deleted host", hosts, err)
	}
}

func TestPluginConfigurationLimitsAndFreshAuthority(t *testing.T) {
	db, actor := integrationFixture(t)
	ctx := context.Background()
	for i := 0; i < 31; i++ {
		if err := db.CreatePluginConfiguration(ctx, actor, PluginConfiguration{ID: fmt.Sprint("config-", i), PluginID: "fixture", Name: "Server"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.CreatePluginConfiguration(ctx, actor, PluginConfiguration{ID: "overflow", PluginID: "fixture", Name: "Server"}); err == nil {
		t.Fatal("configuration limit exceeded")
	}
	key := APIKey{ID: "configuration-key", UserID: actor.ID, Name: "Limited", Scopes: []string{ScopePluginsWrite}, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := CreateLocalAPIKey(ctx, db, testidentity.Account(t, db, actor.User), key, "configuration-hash"); err != nil {
		t.Fatal(err)
	}
	caller, err := db.ResolveAPIKey(ctx, "configuration-hash", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeletePluginConfiguration(ctx, caller, "fixture", "config-0", []string{ScopeHostsWrite}); !errors.Is(err, ErrForbidden) {
		t.Fatal("unowned delegation changed", err)
	}
	if err := db.DeletePluginConfiguration(ctx, caller, "fixture", "fixture", []string{ScopeHostsWrite}); !errors.Is(err, ErrForbidden) {
		t.Fatal("default removal used unowned delegation", err)
	}
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if err := db.CreatePluginConfiguration(ctx, actor, PluginConfiguration{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	if err := db.DeletePluginConfiguration(ctx, actor, "fixture", "config-0", nil); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
}

func TestConfigurationStorageFailuresAreAtomic(t *testing.T) {
	ctx := context.Background()
	fixture := func(t *testing.T) atomicFixture {
		f := newAtomicFixture(t)
		if err := f.db.CreatePluginConfiguration(ctx, f.actor, PluginConfiguration{ID: "config-existing", PluginID: "fixture", Name: "Existing"}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.SavePluginSecrets(ctx, f.actor, "config-existing", 0, []PluginSecretChange{{Name: "token", Ciphertext: []byte("private")}}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.SavePluginSecrets(ctx, f.actor, "fixture", 0, []PluginSecretChange{{Name: "token", Ciphertext: []byte("default-private")}}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.SavePluginSchedule(ctx, f.actor, "fixture", "hash", PluginSchedule{Action: "sync", IntervalMinutes: 15, Enabled: true}, []string{ScopePluginsInvoke}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.SavePluginReport(ctx, f.actor, "fixture", "hash", PluginReportOptions{Action: "sync"}); err != nil {
			t.Fatal(err)
		}
		return f
	}
	checkStorageFaultCases(t, fixture, []atomicCase{
		{"load configurations", true, func(f atomicFixture) error { _, err := f.db.LoadPluginConfigurations(ctx); return err }},
		{"create configuration", false, func(f atomicFixture) error {
			return f.db.CreatePluginConfiguration(ctx, f.actor, PluginConfiguration{ID: "config-new", PluginID: "fixture", Name: "New"})
		}},
		{"delete default", false, func(f atomicFixture) error {
			return f.db.DeletePluginConfiguration(ctx, f.actor, "fixture", "fixture", []string{ScopePluginsInvoke})
		}},
		{"delete configuration", false, func(f atomicFixture) error {
			return f.db.DeletePluginConfiguration(ctx, f.actor, "fixture", "config-existing", []string{ScopePluginsInvoke})
		}},
	})
}

func TestRemovedDefaultKeepsSharedSyncAndImportedHosts(t *testing.T) {
	ctx := context.Background()
	db, actor := integrationFixture(t)
	if _, err := db.SavePluginSecrets(ctx, actor, "proxmox", 0, []PluginSecretChange{{Name: "token", Ciphertext: []byte("encrypted")}}, nil); err != nil {
		t.Fatal(err)
	}
	schedule, err := db.SavePluginSchedule(ctx, actor, "proxmox", "hash", PluginSchedule{Action: "sync", IntervalMinutes: 15, Enabled: true}, []string{ScopePluginsInvoke})
	if err != nil {
		t.Fatal(err)
	}
	target, err := db.SaveNotificationTarget(ctx, actor, NotificationTarget{ID: "hook", Name: "Ops", Type: "webhook", Method: "POST", Body: "$job", ContentType: "text/plain", Enabled: true, Endpoint: &NotificationEndpoint{URL: "https://hook.test"}}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	options, err := db.SavePluginReport(ctx, actor, "proxmox", "hash", PluginReportOptions{Action: "sync", TargetID: target.ID, TargetVersion: target.Version})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.BeginPluginReport(ctx, actor, "proxmox", "proxmox", "hash", "sync", "runtime", "attempt"); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishPluginReport(ctx, "proxmox", "sync", "attempt", "failed", "sent"); err != nil {
		t.Fatal(err)
	}
	if result, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "origin", []PluginHost{imported("qemu/100", "home")}, []string{"qemu/100"}, true); err != nil || result.Created != 1 {
		t.Fatal(result, err)
	}
	if err := db.DeletePluginConfiguration(ctx, actor, "proxmox", "proxmox", []string{ScopePluginsInvoke}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeletePluginConfiguration(ctx, actor, "proxmox", "proxmox", nil); err == nil {
		t.Fatal("removed default removed again")
	}
	if err := db.FinishPluginReport(ctx, "proxmox", "sync", "attempt", "succeeded", "disabled"); err != nil {
		t.Fatal(err)
	}
	metadata, err := db.PluginSecretMetadata(ctx, actor, "proxmox")
	if err != nil || metadata.Version != 0 || len(metadata.Names) != 0 {
		t.Fatal(metadata, err)
	}
	current, err := db.PluginSchedule(ctx, actor, "proxmox")
	if err != nil || !reflect.DeepEqual(current, schedule) {
		t.Fatal("shared schedule changed", current, err)
	}
	report, err := db.PluginReport(ctx, actor, "proxmox", "proxmox", "sync")
	if err != nil || report.State != "never" || report.StartedAt != 0 || report.FinishedAt != 0 || report.RuntimeID != "" || report.Notification != "disabled" || report.TargetID != target.ID || report.Version != options.Version {
		t.Fatal("shared subscription or execution reset incorrect", report, err)
	}
	hosts, err := db.Hosts(ctx, actor)
	if err != nil || len(hosts) != 1 || hosts[0].Name != "home" {
		t.Fatal("removal deleted imported host", hosts, err)
	}
	values, err := db.LoadPluginConfigurations(ctx)
	if err != nil || !reflect.DeepEqual(values, []PluginConfiguration{{ID: "proxmox", PluginID: "proxmox"}}) {
		t.Fatal("removal not persisted", values, err)
	}
	for i := 0; i < 32; i++ {
		if err := db.CreatePluginConfiguration(ctx, actor, PluginConfiguration{ID: fmt.Sprint("config-", i), PluginID: "proxmox", Name: "Server"}); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := db.CreatePluginConfiguration(ctx, actor, PluginConfiguration{ID: "overflow", PluginID: "proxmox", Name: "Overflow"}); err == nil {
		t.Fatal("more than 32 live servers")
	}
}
