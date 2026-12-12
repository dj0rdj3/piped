package execution

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"piped/internal/jobs"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"piped/internal/capacity"
	"piped/internal/store"
	"piped/tests/testdatabase"
)

type capacityFixture struct{ limited atomic.Bool }

func (fixture *capacityFixture) State() capacity.State {
	available := uint64(1024)
	if fixture.limited.Load() {
		available = 255
	}
	return capacity.State{Known: true, Limited: fixture.limited.Load(), AvailableMiB: available, MinimumMiB: 256}
}

func capacityEngineFixture(t *testing.T, guard *capacityFixture) *engineFixture {
	t.Helper()
	driver, dsn := testdatabase.Settings(t)
	configuration := store.Config{Driver: driver, DSN: dsn, Path: filepath.Join(t.TempDir(), "data", "piped.db")}
	return newFixtureWithDatabase(t, "parallel", false, configuration, capacity.WithMonitor(context.Background(), guard))
}

func TestCapacityStopsNewRunsWithoutBreakingIdempotentAdmissionOrReadiness(t *testing.T) {
	guard := &capacityFixture{}
	f := capacityEngineFixture(t, guard)
	started := atomic.Int64{}
	f.engine.runner = func(ctx context.Context, _ store.Connection, _ string, _ io.Writer, _ func(io.WriteCloser), _ func(ssh.PublicKey) error) (*int, error) {
		started.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	request := StartRequest{JobID: f.job.ID, Version: f.job.Version, RequestID: "capacity-original"}
	run, err := f.engine.Start(context.Background(), f.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	guard.limited.Store(true)
	retry, err := f.engine.Start(context.Background(), f.actor, request)
	if err != nil || retry.ID != run.ID {
		t.Fatal("capacity pressure lost a prior durable acknowledgement", retry, err)
	}
	request.RequestID = "capacity-new"
	if _, err := f.engine.Start(context.Background(), f.actor, request); !errors.Is(err, capacity.ErrLimited) {
		t.Fatal("low space admitted new work", err)
	}
	if f.engine.Ready() {
		t.Fatal("limited capacity remained ready")
	}
	status, err := f.engine.Runtime(context.Background(), f.actor)
	if err != nil || !status.CapacityKnown || !status.CapacityLimited || status.AvailableDiskMiB != 255 || status.MinimumDiskMiB != 256 {
		t.Fatal("aggregate capacity missing", status, err)
	}
	runs, err := f.db.Runs(context.Background(), f.actor, f.job.ID)
	if err != nil || len(runs) != 1 {
		t.Fatal("failed admission wrote history", runs, err)
	}
	guard.limited.Store(false)
	if !f.engine.Ready() {
		t.Fatal("readiness did not recover after space returned")
	}
	f.engine.Close()
}

func TestLowCapacityStopsAnOutputProducerOnlyAfterItsBytesAreDurable(t *testing.T) {
	guard := &capacityFixture{}
	f := capacityEngineFixture(t, guard)
	f.engine.runner = func(_ context.Context, connection store.Connection, _ string, output io.Writer, _ func(io.WriteCloser), _ func(ssh.PublicKey) error) (*int, error) {
		if connection.Host.ID != f.hosts[0].ID {
			code := 0
			return &code, nil
		}
		guard.limited.Store(true)
		count, err := output.Write([]byte("last durable block\n"))
		// The demand-driven buffer can defer until Close; both paths must retain the
		// bytes, fail the host publicly, and never report successful completion.
		if count != len("last durable block\n") {
			t.Error("buffer did not accept the bounded final block", count)
		}
		return nil, err
	}
	run := startFixture(t, f)
	result := finished(t, f, run.ID)
	var host store.RunHost
	for _, candidate := range result.Hosts {
		if candidate.HostID == f.hosts[0].ID {
			host = candidate
		}
	}
	if host.Status != "failed" || host.Message != "Execution stopped because local storage capacity is low or unavailable" {
		t.Fatal("capacity failure was silent or acknowledged as success", host)
	}
	chunks, err := f.db.RunOutput(context.Background(), f.actor, run.ID, f.hosts[0].ID, 0)
	if err != nil || len(chunks) != 1 || string(chunks[0].Data) != "last durable block\n" {
		t.Fatal("disk guard discarded committed output", chunks, err)
	}
}

func TestLowCapacitySkipsScheduledOccurrencesWithoutReplayingThemLater(t *testing.T) {
	guard := &capacityFixture{}
	f := capacityEngineFixture(t, guard)
	job, err := jobService(t, f.db, f.vault).Save(context.Background(), f.actor, f.job.ID, jobs.Input{Name: f.job.Name, Script: f.job.Script, HostIDs: []string{f.hosts[0].ID}, ExecutionMode: "parallel", Version: f.job.Version, Schedule: &store.JobSchedule{Enabled: true, Cron: "* * * * *"}})
	if err != nil {
		t.Fatal(err)
	}
	f.job = job
	at := time.Now().Add(2 * time.Hour).Truncate(time.Minute)
	clock := atomic.Int64{}
	clock.Store(at.Unix())
	f.engine.mu.Lock()
	f.engine.now = func() time.Time { return time.Unix(clock.Load(), 0) }
	f.engine.scheduleMinute = at.Add(-time.Minute).Unix()
	f.engine.mu.Unlock()
	guard.limited.Store(true)
	f.engine.runSchedules(at)
	if runs := schedulerRuns(t, f); len(runs) != 0 {
		t.Fatal("disk pressure admitted scheduled work", runs)
	}
	guard.limited.Store(false)
	f.engine.runSchedules(at)
	if runs := schedulerRuns(t, f); len(runs) != 0 {
		t.Fatal("missed scheduled slot was replayed", runs)
	}
	f.engine.runner = func(context.Context, store.Connection, string, io.Writer, func(io.WriteCloser), func(ssh.PublicKey) error) (*int, error) {
		code := 0
		return &code, nil
	}
	next := at.Add(time.Minute)
	clock.Store(next.Unix())
	f.engine.runSchedules(next)
	runs := schedulerRuns(t, f)
	if len(runs) != 1 || runs[0].ScheduledAt != next.Unix() {
		t.Fatal("new scheduled slots did not resume", runs)
	}
	finished(t, f, runs[0].ID)
}
