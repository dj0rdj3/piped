package plugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"piped/internal/store"
)

func TestOfficialReplacementPreservesApprovalAndDoesNotInstallOrEnablePackages(t *testing.T) {
	mft := manifest()
	mft.Backend, mft.Actions = "", nil
	old := archive(t, mft, nil)
	origin := fmt.Sprintf("%x", sha256.Sum256(old))
	mft.Version = "2.0.0"
	updated := archive(t, mft, nil)
	digest := fmt.Sprintf("%x", sha256.Sum256(updated))
	directory := t.TempDir()
	path := filepath.Join(directory, "fixture.piped-plugin")
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	for _, approval := range []string{"", origin, digest} {
		approved := map[string]string{}
		if approval != "" {
			approved["fixture"] = approval
		}
		packages, err := loadPackages(directory, approved, map[string][]byte{origin: updated, strings.Repeat("b", 64): updated})
		if err != nil || len(packages) != 1 || packages[0].Manifest.Version != "2.0.0" || packages[0].SHA256 != digest || packages[0].Enabled != (approval != "") {
			t.Fatal(packages, err)
		}
		if approval != "" && packages[0].approvalFingerprint() != approval {
			t.Fatal("approval identity changed")
		}
		retained, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(retained, old) {
			t.Fatal("installed archive was rewritten", err)
		}
	}
	// Matching only a manifest ID must leave a locally modified/third-party archive alone.
	mft.Version = "3.0.0"
	thirdParty := archive(t, mft, nil)
	if err := os.WriteFile(path, thirdParty, 0600); err != nil {
		t.Fatal(err)
	}
	thirdHash := fmt.Sprintf("%x", sha256.Sum256(thirdParty))
	packages, err := loadPackages(directory, map[string]string{"fixture": thirdHash}, map[string][]byte{origin: updated})
	if err != nil || packages[0].SHA256 != thirdHash || packages[0].Manifest.Version != "3.0.0" {
		t.Fatal("third-party archive was adopted", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	packages, err = loadPackages(directory, nil, map[string][]byte{origin: updated})
	if err != nil || len(packages) != 0 {
		t.Fatal("uninstalled plugin was installed", packages, err)
	}
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	mft.ID = "different"
	for _, replacement := range [][]byte{[]byte("invalid"), archive(t, mft, nil)} {
		if _, err := loadPackages(directory, nil, map[string][]byte{origin: replacement}); err == nil {
			t.Fatal("invalid official replacement was accepted")
		}
	}
}

func TestOfficialUpdateAndRollbackPreserveConfigurationsSecretsStorageAndSchedules(t *testing.T) {
	ctx := context.Background()
	mft := manifest()
	mft.Configurations = true
	mft.Secrets = []string{"token"}
	mft.Capabilities = []string{"secrets:read", "storage:read", "storage:write", "schedule:write", "notifications:send"}
	mft.Actions = append(mft.Actions, "rejected")
	mft.Reports = []string{"rejected"}
	m, db, actor, _ := secretFixture(t, mft)
	original := m.entries[0].SHA256
	created, err := m.CreateConfiguration(ctx, actor, "fixture", "Lab")
	if err != nil {
		t.Fatal(err)
	}
	secret := "retained-private-value"
	if _, err := m.SaveSecrets(ctx, actor, created.ConfigurationID, 0, []SecretChange{{Name: "token", Value: &secret}}); err != nil {
		t.Fatal(err)
	}
	storagePath := filepath.Join(m.config.DataDirectory, created.ConfigurationID, "retained.txt")
	if err := os.WriteFile(storagePath, []byte("retained file"), 0600); err != nil {
		t.Fatal(err)
	}
	call := &invocation{entry: m.find(created.ConfigurationID), actor: actor}
	schedule, err := m.scheduleCall(ctx, call, "schedule.set", json.RawMessage(`{"action":"echo","enabled":true,"interval_minutes":1}`))
	if err != nil {
		t.Fatal(err)
	}
	deliveries := make(chan string, 2)
	m.config.Notify = func(_ context.Context, target store.NotificationTarget, _, _ string) error {
		deliveries <- target.ID
		return nil
	}
	target, err := db.SaveNotificationTarget(ctx, actor, store.NotificationTarget{ID: "official-hook", Name: "Ops", Type: "webhook", Method: "POST", ContentType: "text/plain", Body: "$status", Enabled: true, Endpoint: &store.NotificationEndpoint{URL: "https://ops.example.test/hook"}}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(store.PluginReportOptions{Action: "rejected", TargetID: target.ID, TargetVersion: target.Version})
	if _, err := m.reportCall(ctx, call, "notifications.set", input); err != nil {
		t.Fatal(err)
	}
	config := m.config
	m.Close()
	mft.Version = "2.0.0"
	updated := archive(t, mft, guest(t))
	for _, phase := range []string{"updated", "rolled back"} {
		if phase == "updated" {
			config.OfficialUpdates = map[string][]byte{original: updated}
		} else {
			config.OfficialUpdates = nil
		}
		restarted, err := New(ctx, config)
		if err != nil {
			t.Fatal(phase, err)
		}
		defer restarted.Close()
		configuration := restarted.find(created.ConfigurationID)
		if configuration == nil || configuration.ConfigurationName != "Lab" || !configuration.Enabled || configuration.approvalFingerprint() != original {
			t.Fatal("configuration or approval changed", phase)
		}
		if phase == "updated" && configuration.Manifest.Version != "2.0.0" || phase == "rolled back" && configuration.Manifest.Version != "1.0.0" {
			t.Fatal("wrong code selected", phase)
		}
		if result, err := restarted.Invoke(ctx, actor, created.ConfigurationID, "echo", json.RawMessage(`{"preserved":true}`)); err != nil || string(result.Data["input"]) != `{"preserved":true}` {
			t.Fatal(result, err)
		}
		if values, err := db.PluginSecretsSnapshot(ctx, actor, created.ConfigurationID, -1); err != nil || len(values) != 1 {
			t.Fatal("encrypted settings lost", err)
		}
		if retained, err := os.ReadFile(storagePath); err != nil || string(retained) != "retained file" {
			t.Fatal("private files lost", err)
		}
		scheduleInput, _ := json.Marshal(store.PluginSchedule{Action: "echo", Enabled: true, IntervalMinutes: 1, Version: schedule.Version})
		schedule, err = restarted.scheduleCall(ctx, &invocation{entry: configuration, actor: actor}, "schedule.set", scheduleInput)
		if err != nil {
			t.Fatal("schedule edit lost approval", phase, err)
		}
		claimed, err := db.ClaimPluginSchedule(ctx, created.ConfigurationID, original, time.Unix(schedule.NextRun, 0))
		if err != nil || claimed.Schedule().Configuration != created.ConfigurationID {
			t.Fatal("schedule approval lost", phase, claimed, err)
		}
		if result, err := restarted.Invoke(ctx, claimed, created.ConfigurationID, "echo", json.RawMessage(`{"scheduled":true}`)); err != nil || string(result.Data["input"]) != `{"scheduled":true}` {
			t.Fatal("scheduled action did not survive", phase, result, err)
		}
		identity := claimed.Schedule()
		identity.Approval = strings.Repeat("0", 64)
		claimed.Identity = identity
		if _, err := restarted.Invoke(ctx, claimed, created.ConfigurationID, "echo", json.RawMessage(`{}`)); err == nil {
			t.Fatal("unrelated schedule approval was accepted")
		}
		schedule, err = db.PluginSchedule(ctx, actor, created.ConfigurationID)
		if err != nil || !schedule.Enabled {
			t.Fatal(schedule, err)
		}
		report, err := restarted.ActionStatus(ctx, actor, created.ConfigurationID, "rejected")
		if err != nil {
			t.Fatal(err)
		}
		reportInput, _ := json.Marshal(store.PluginReportOptions{Action: "rejected", TargetID: target.ID, TargetVersion: target.Version, Version: report.Version})
		if _, err := restarted.reportCall(ctx, &invocation{entry: configuration, actor: actor}, "notifications.set", reportInput); err != nil {
			t.Fatal("notification edit lost approval", phase, err)
		}
		result, err := restarted.Invoke(ctx, actor, created.ConfigurationID, "rejected", json.RawMessage(`{}`))
		if err != nil || result.Error != "Fixture rejection" {
			t.Fatal("notification failure fixture was not reached", result, err)
		}
		select {
		case id := <-deliveries:
			if id != target.ID {
				t.Fatal("notification target changed", id)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("approved notification did not survive", phase)
		}
		restarted.Close()
	}
	if (&Package{SHA256: "ordinary"}).approvalFingerprint() != "ordinary" {
		t.Fatal("ordinary archive identity changed")
	}
	if _, err := db.PluginSchedule(ctx, store.Actor{}, created.ConfigurationID); err == nil {
		t.Fatal("anonymous plugin settings read succeeded")
	}
}

func TestKnownOfficialApprovalFollowsLaterUpdatesAndRollback(t *testing.T) {
	mft := manifest()
	mft.Backend, mft.Actions = "", nil
	installed := archive(t, mft, nil)
	origin := fmt.Sprintf("%x", sha256.Sum256(installed))
	mft.Version = "2.0.0"
	second := archive(t, mft, nil)
	approved := fmt.Sprintf("%x", sha256.Sum256(second))
	mft.Version = "3.0.0"
	third := archive(t, mft, nil)
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "fixture.piped-plugin"), installed, 0600); err != nil {
		t.Fatal(err)
	}
	for _, selected := range [][]byte{third, second} {
		packages, err := loadPackages(directory, map[string]string{"fixture": approved}, map[string][]byte{origin: selected, approved: selected})
		if err != nil || len(packages) != 1 || !packages[0].Enabled || packages[0].approvalFingerprint() != approved {
			t.Fatal("known official approval was lost on later update or rollback", err)
		}
		if packages[0].SHA256 != fmt.Sprintf("%x", sha256.Sum256(selected)) {
			t.Fatal("wrong official code selected")
		}
	}
	if _, err := loadPackages(directory, map[string]string{"fixture": approved}, map[string][]byte{origin: third, approved: second}); err == nil {
		t.Fatal("approval for a different replacement was adopted")
	}
	if _, err := loadPackages(directory, map[string]string{"fixture": strings.Repeat("f", 64)}, map[string][]byte{origin: third}); err == nil {
		t.Fatal("unknown approval was adopted")
	}
}
