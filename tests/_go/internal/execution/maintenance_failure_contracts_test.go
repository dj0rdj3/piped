package execution

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"piped/internal/store"
)

type maintenanceFixture struct {
	jobs    func() ([]store.ScheduledJob, error)
	reclaim func(context.Context, context.Context) error
	calls   int
}

func (*maintenanceFixture) SupportsServerReclamation() bool { return true }
func (f *maintenanceFixture) ScheduledJobs(context.Context) ([]store.ScheduledJob, error) {
	if f.jobs != nil {
		return f.jobs()
	}
	return nil, nil
}
func (f *maintenanceFixture) ReclaimServerOutput(ctx, interrupt context.Context) error {
	f.calls++
	return f.reclaim(ctx, interrupt)
}

func TestMaintenanceDefersForManualAdmissionAndReportsFailedReclamation(t *testing.T) {
	var logs bytes.Buffer
	fixture := &maintenanceFixture{reclaim: func(context.Context, context.Context) error { return errors.New("fixture reclamation refused") }}
	engine := &Engine{maintenance: fixture, runtimeOwner: &runtimeOwner{ctx: context.Background(), logger: slog.New(slog.NewTextHandler(&logs, nil))}, now: time.Now}
	engine.manualAdmissions = 1
	engine.reclaimServerOutput()
	if fixture.calls != 0 || engine.maintenanceCancel != nil {
		t.Fatal("maintenance bypassed pending manual admission")
	}
	engine.manualAdmissions = 0
	engine.reclaimServerOutput()
	if fixture.calls != 1 || engine.maintenanceCancel != nil || engine.maintenanceEstimate <= 0 || !strings.Contains(logs.String(), "reclamation deferred") {
		t.Fatal("failed reclamation leaked priority or was hidden", fixture.calls, logs.String())
	}
}

func TestMaintenanceRejectsCorruptSchedulesAndCancellationAfterLookup(t *testing.T) {
	for _, scenario := range []string{"invalid schedule", "cancelled lookup"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fixture := &maintenanceFixture{jobs: func() ([]store.ScheduledJob, error) {
				cron := "invalid schedule"
				if scenario == "cancelled lookup" {
					cron = "0 0 1 1 *"
					cancel()
				}
				return []store.ScheduledJob{{ID: "fixture", Cron: cron}}, nil
			}}
			engine := &Engine{maintenance: fixture, now: func() time.Time { return time.Date(2026, time.July, 6, 12, 0, 0, 0, time.Local) }, maintenanceEstimate: 2 * time.Minute}
			allowed, err := engine.maintenanceWindow(ctx)
			if allowed || err == nil {
				t.Fatal("unsafe maintenance window accepted", scenario, err)
			}
			if scenario == "cancelled lookup" && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation cause lost", err)
			}
		})
	}
}

type reclamationStepFixture struct {
	step   func(context.Context) (bool, error)
	closed bool
}

func (f *reclamationStepFixture) Step(ctx context.Context) (bool, error) { return f.step(ctx) }
func (f *reclamationStepFixture) Close() error                           { f.closed = true; return nil }

type reclamationLogFixture struct {
	buffer bytes.Buffer
	cancel context.CancelFunc
}

func (f *reclamationLogFixture) Write(data []byte) (int, error) {
	n, err := f.buffer.Write(data)
	f.cancel()
	return n, err
}

func TestReclamationWorkerReportsFailuresYieldsAndJoinsConnection(t *testing.T) {
	for _, scenario := range []string{"failed step", "more pages"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			logs := &reclamationLogFixture{cancel: cancel}
			calls := 0
			fixture := &reclamationStepFixture{step: func(context.Context) (bool, error) {
				calls++
				if scenario == "failed step" {
					return false, errors.New("fixture vacuum unavailable")
				}
				if calls == 2 {
					cancel()
					return false, context.Canceled
				}
				return true, nil
			}}
			var workers sync.WaitGroup
			startSQLiteReclamation(ctx, slog.New(slog.NewTextHandler(logs, nil)), fixture, &workers)
			done := make(chan struct{})
			go func() { workers.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("reclamation did not yield or join after cancellation")
			}
			expected := 1
			if scenario == "more pages" {
				expected = 2
			}
			if calls != expected || !fixture.closed {
				t.Fatal("reclamation retained connection or retried failed work", calls, fixture.closed)
			}
			if scenario == "failed step" && !strings.Contains(logs.buffer.String(), "reclamation failed") {
				t.Fatal("maintenance failure was hidden")
			}
		})
	}
}

func TestMaintenanceCannotOvertakeActiveWorkOrFailedScheduleLookup(t *testing.T) {
	for _, scenario := range []string{"active run", "pending schedules", "failed lookup"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := &maintenanceFixture{}
			engine := &Engine{maintenance: fixture, runtimeOwner: &runtimeOwner{ctx: context.Background()}, now: time.Now, active: map[string]*runController{}}
			switch scenario {
			case "active run":
				engine.active["running"] = &runController{}
			case "pending schedules":
				engine.schedulePending = 1
			case "failed lookup":
				fixture.jobs = func() ([]store.ScheduledJob, error) { return nil, io.ErrUnexpectedEOF }
			}
			engine.reclaimServerOutput()
			if fixture.calls != 0 || engine.maintenanceCancel != nil {
				t.Fatal("maintenance ignored priority or leaked cancellation", scenario, fixture.calls)
			}
		})
	}
}

func TestCompressionWorkerReportsStorageFailureAndJoinsShutdown(t *testing.T) {
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "private", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var logs bytes.Buffer
	sink := &compressionLogFixture{buffer: &logs, cancel: cancel}
	var workers sync.WaitGroup
	worker := &maintenanceWorker{db: db, archiveReady: make(chan struct{}, 1), retentionDays: 7, reclaim: func() {}}
	worker.start(ctx, slog.New(slog.NewTextHandler(sink, nil)), nil, &workers)
	done := make(chan struct{})
	go func() { workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("failed compression retained shutdown worker")
	}
	if !strings.Contains(logs.String(), "execution log compression failed") {
		t.Fatal("storage failure was hidden", logs.String())
	}
}

type compressionLogFixture struct {
	buffer *bytes.Buffer
	cancel context.CancelFunc
}

func (w *compressionLogFixture) Write(data []byte) (int, error) {
	n, err := w.buffer.Write(data)
	if bytes.Contains(data, []byte("execution log compression failed")) {
		w.cancel()
	}
	return n, err
}
