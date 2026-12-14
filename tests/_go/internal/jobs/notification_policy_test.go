package jobs

import (
	"context"
	"errors"
	"testing"

	jobmodel "piped/internal/jobs/model"
	"piped/internal/store"
)

func TestNotificationPolicyDefaultsPreservationCopyAndValidation(t *testing.T) {
	service, db, actor, hosts := jobHarness(t)
	ctx := context.Background()
	input := jobInput(hosts)
	job, err := service.Save(ctx, actor, "", input)
	if err != nil || job.NotificationPolicy != "always" {
		t.Fatal("new jobs must notify every time", job, err)
	}
	input.Version, input.NotificationPolicy = job.Version, "non_success"
	job, err = service.Save(ctx, actor, job.ID, input)
	if err != nil || job.NotificationPolicy != "non_success" {
		t.Fatal("failure-only setting was not saved", job, err)
	}
	input.Version, input.NotificationPolicy = job.Version, ""
	job, err = service.Save(ctx, actor, job.ID, input)
	if err != nil || job.NotificationPolicy != "non_success" {
		t.Fatal("omission changed the setting", job, err)
	}
	admission, err := db.AdmitRun(ctx, actor, store.RunAdmission{ID: "policy-snapshot", RequestID: "policy-snapshot", JobID: job.ID, Version: job.Version})
	if err != nil {
		t.Fatal(err)
	}
	connections := admission.(store.CreatedRun).Connections
	if len(connections) != 2 {
		t.Fatal("admission lost the two selected hosts", len(connections))
	}
	for _, connection := range connections {
		if connection.NotificationPolicy != "non_success" {
			t.Fatal("admission lost notification policy")
		}
	}
	input.Version, input.CopyFrom, input.Name = 0, &jobmodel.JobCopy{ID: job.ID, Version: job.Version}, "Copied"
	copied, err := service.Save(ctx, actor, "", input)
	if err != nil || copied.NotificationPolicy != "non_success" {
		t.Fatal("copy lost policy", copied, err)
	}
	input.NotificationPolicy, input.Name = "always", "Explicit copy"
	copied, err = service.Save(ctx, actor, "", input)
	if err != nil || copied.NotificationPolicy != "always" {
		t.Fatal("explicit copy policy ignored", copied, err)
	}
	input.CopyFrom, input.Version, input.Name = nil, job.Version, job.Name
	for _, invalid := range []string{"failure", "ALWAYS", " always", "non_success ", "succeeded"} {
		input.NotificationPolicy = invalid
		if _, err := service.Save(ctx, actor, job.ID, input); !errors.Is(err, ErrInput) {
			t.Fatal("invalid policy accepted", invalid, err)
		}
	}
	input.NotificationPolicy = "always"
	updated, err := service.Save(ctx, actor, job.ID, input)
	if err != nil || updated.NotificationPolicy != "always" {
		t.Fatal("could not restore all notifications", updated, err)
	}
	for _, connection := range connections {
		if connection.NotificationPolicy != "non_success" {
			t.Fatal("edit changed admitted policy")
		}
	}
	listed, err := service.List(ctx, actor)
	if err != nil || len(listed) != 3 {
		t.Fatal(listed, err)
	}
	for _, current := range listed {
		if current.ID == job.ID && current.NotificationPolicy != "always" {
			t.Fatal("read lost saved policy")
		}
	}
}
