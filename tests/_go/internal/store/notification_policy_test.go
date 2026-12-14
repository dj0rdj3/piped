package store

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestNotificationPolicySurvivesRecoveryAndLegacyDefaults(t *testing.T) {
	ctx := context.Background()
	source, actor, job := scheduledJobFixture(t)
	job.NotificationPolicy = "non_success"
	saved, err := source.SaveJob(ctx, actor, job, nil, false)
	if err != nil || saved.NotificationPolicy != "non_success" {
		t.Fatal("policy save failed", err)
	}
	var snapshot bytes.Buffer
	if err := source.ExportSnapshot(ctx, &snapshot, nil); err != nil {
		t.Fatal(err)
	}
	target := openTest(t)
	if err := target.ImportSnapshot(ctx, bytes.NewReader(snapshot.Bytes()), strings.Repeat("a", 64), nil); err != nil {
		t.Fatal(err)
	}
	user, err := target.UserByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	restored, err := target.Jobs(ctx, actorFor(t, target, user, "restored-policy-session"))
	if err != nil || len(restored) != 1 || restored[0].NotificationPolicy != "non_success" {
		t.Fatal("recovery lost policy", restored, err)
	}
	legacy, _ := legacySnapshotFixture(t)
	historical := openTest(t)
	if err := historical.ImportSnapshot(ctx, bytes.NewReader(legacy), strings.Repeat("b", 64), nil); err != nil {
		t.Fatal(err)
	}
	// Published beta7 data must receive the additive migration's all-outcomes default.
	var total, always int
	if err := historical.db.QueryRowContext(ctx, "SELECT COUNT(*), SUM(CASE WHEN notification_policy = 'always' THEN 1 ELSE 0 END) FROM jobs").Scan(&total, &always); err != nil || total == 0 || always != total {
		t.Fatal("legacy policy default changed", total, always, err)
	}
}
