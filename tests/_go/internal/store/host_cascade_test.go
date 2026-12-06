package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestHostDeletionCascadesTargetsAndPausesEmptySchedules(t *testing.T) {
	db, actor, initial := scheduledJobFixture(t)
	ctx := context.Background()
	host, err := db.SaveHost(ctx, actor, Host{ID: "other", Name: "Other", Address: "localhost", Port: 22, Username: "root", Tags: []string{"fleet"}}, []byte("encrypted"), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	first, err := db.SaveHost(ctx, actor, Host{ID: "host", Version: 1, Name: "Host", Address: "localhost", Port: 22, Username: "root", Tags: []string{"fleet"}}, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []Job{
		{ID: "mixed", Name: "Mixed", HostIDs: []string{"host", host.ID}},
		{ID: "tagged", Name: "Tagged", HostTags: []string{"fleet"}},
		{ID: "excluded", Name: "Excluded", HostTags: []string{"fleet"}, ExcludedHostIDs: []string{host.ID}},
		{ID: "unrelated", Name: "Unrelated", HostIDs: []string{host.ID}},
	} {
		job.Script, job.ExecutionMode = "true", "sequential"
		job.Schedule = &JobSchedule{Cron: "* * * * *", Enabled: true}
		if _, err := db.SaveJob(ctx, actor, job, nil, true); err != nil {
			t.Fatal(err)
		}
	}
	admitted, err := db.AdmitRun(ctx, actor, RunAdmission{ID: "before-delete", RequestID: "before-delete", JobID: initial.ID, Version: initial.Version})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteHost(ctx, actor, first.ID, first.Version+1); !errors.Is(err, ErrHostChanged) {
		t.Fatal(err)
	}
	if err := db.DeleteHost(ctx, actor, first.ID, first.Version); err != nil {
		t.Fatal(err)
	}
	listed, err := db.Jobs(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range listed {
		switch job.ID {
		case "job", "excluded":
			if job.Schedule.Enabled || job.Version != 2 {
				t.Fatalf("empty definition still enabled: %+v", job)
			}
		case "mixed", "tagged":
			if !job.Schedule.Enabled || job.Version != 2 {
				t.Fatalf("surviving targets paused: %+v", job)
			}
		case "unrelated":
			if !job.Schedule.Enabled || job.Version != 1 {
				t.Fatalf("unrelated job changed: %+v", job)
			}
		}
		for _, id := range job.HostIDs {
			if id == first.ID {
				t.Fatal("deleted explicit target retained")
			}
		}
	}
	// A stale reviewed definition cannot execute after the cascade.
	if _, err := db.AdmitRun(ctx, actor, RunAdmission{ID: "stale", RequestID: "stale", JobID: initial.ID, Version: 1}); !errors.Is(err, ErrJobChanged) {
		t.Fatal(err)
	}
	if _, err := db.AdmitRun(ctx, actor, RunAdmission{ID: "empty", RequestID: "empty", JobID: initial.ID, Version: 2}); !errors.Is(err, ErrJobTargets) {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour).Truncate(time.Minute)
	if _, err := db.CreateScheduledRun(ctx, "scheduled", initial.ID, 2, at.Unix(), func() time.Time { return at }); !errors.Is(err, ErrScheduleSkipped) {
		t.Fatal(err)
	}
	history, err := db.Run(ctx, actor, admitted.(CreatedRun).Run.ID)
	if err != nil || len(history.Hosts) != 1 || history.Hosts[0].HostID != first.ID {
		t.Fatal("admitted history changed", history, err)
	}
	// Deleting an excluded host removes exclusions too and does not restart paused schedules.
	if err := db.DeleteHost(ctx, actor, host.ID, host.Version); err != nil {
		t.Fatal(err)
	}
	listed, err = db.Jobs(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range listed {
		if job.Schedule.Enabled || len(job.HostIDs) != 0 || len(job.ExcludedHostIDs) != 0 {
			t.Fatalf("dangling targets or enabled empty schedule: %+v", job)
		}
	}
}

func TestEmptySchedulesCannotBeEnabledAndFailedSaveRollsBack(t *testing.T) {
	db, actor, job := scheduledJobFixture(t)
	ctx := context.Background()
	job.HostIDs = nil
	job.HostTags = []string{"no-members"}
	if _, err := db.SaveJob(ctx, actor, job, nil, false); !errors.Is(err, ErrJobTargets) {
		t.Fatal(err)
	}
	listed, err := db.Jobs(ctx, actor)
	if err != nil || len(listed) != 1 || listed[0].Version != 1 || len(listed[0].HostIDs) != 1 || !listed[0].Schedule.Enabled {
		t.Fatal("failed save was partial", listed, err)
	}
	job.ID, job.Name, job.Version = "empty-new", "Empty", 0
	if _, err := db.SaveJob(ctx, actor, job, nil, true); !errors.Is(err, ErrJobTargets) {
		t.Fatal(err)
	}
	job.Schedule.Enabled = false
	if _, err := db.SaveJob(ctx, actor, job, nil, true); err != nil {
		t.Fatal("paused future tag must remain valid", err)
	}
}
