package capacity

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func awaitSample(t *testing.T, monitor *Monitor) State {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if latest := monitor.latest.Load(); latest != nil {
			return monitor.State()
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("capacity probe did not finish")
	return State{}
}

func TestCapacityDefaultsAndExplicitDisableUseConstantTimeChecks(t *testing.T) {
	if DefaultMinimumMiB != 256 {
		t.Fatal("safe default changed")
	}
	if err := Check(context.Background()); err != nil {
		t.Fatal("missing optional monitor broke tests or CLI operations", err)
	}
	disabled := Watch(context.Background(), 0, "/not/a/real/path")
	if state := disabled.State(); !state.Known || state.Limited || state.MinimumMiB != 0 {
		t.Fatal("disabled guard still probes or blocks", state)
	}
	select {
	case <-disabled.done:
	default:
		t.Fatal("disabled monitor created a probe worker")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	monitor := Watch(ctx, 1, t.TempDir())
	state := awaitSample(t, monitor)
	if !state.Known || state.Limited || state.AvailableMiB < 1 || state.MinimumMiB != 1 {
		t.Fatal("local capacity not reported", state)
	}
	inherited := Inherit(context.Background(), WithMonitor(ctx, monitor))
	if FromContext(inherited) != monitor {
		t.Fatal("admission lost its configured guard")
	}
	if err := Check(inherited); err != nil {
		t.Fatal(err)
	}
	cancel()
	<-monitor.done
	if err := Check(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled probe context accepted", err)
	}
}

func TestCapacityUsesSmallestVolumeAndFailsClosedForUnknownOrStaleSamples(t *testing.T) {
	for _, mode := range []string{"smallest", "below reserve", "probe failed", "no paths"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			monitor := &Monitor{minimum: 256, now: time.Now, done: make(chan struct{})}
			paths := []string{"", "first", "second"}
			if mode == "no paths" {
				paths = nil
			}
			calls := atomic.Int64{}
			go monitor.watch(ctx, paths, func(path string) (uint64, error) {
				calls.Add(1)
				if mode == "probe failed" {
					return 0, errors.New("private filesystem error")
				}
				if path == "first" {
					return 1024, nil
				}
				if mode == "below reserve" {
					return 255, nil
				}
				return 256, nil
			})
			state := awaitSample(t, monitor)
			if mode == "smallest" {
				if !state.Known || state.Limited || state.AvailableMiB != 256 || calls.Load() != 2 {
					t.Fatal(state, calls.Load())
				}
			} else if !state.Limited {
				t.Fatal("unavailable capacity accepted", state)
			}
			cancel()
			<-monitor.done
		})
	}
	now := time.Now()
	monitor := &Monitor{minimum: 256, now: func() time.Time { return now }}
	if state := monitor.State(); state.Known || !state.Limited {
		t.Fatal("uninitialized monitor is ready", state)
	}
	monitor.latest.Store(&sample{State: State{Known: true, AvailableMiB: 1024, MinimumMiB: 256}, checked: now.Add(-16 * time.Second)})
	if state := monitor.State(); state.Known || !state.Limited || state.AvailableMiB != 0 {
		t.Fatal("stale capacity leaked as current", state)
	}
	if err := Check(WithMonitor(context.Background(), monitor)); !errors.Is(err, ErrLimited) {
		t.Fatal(err)
	}
}

func TestBlockedFilesystemProbeCannotMultiplyRequestWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	monitor := &Monitor{minimum: 256, now: time.Now, done: make(chan struct{})}
	entered, release := make(chan struct{}), make(chan struct{})
	var probes atomic.Int64
	go monitor.watch(ctx, []string{"fixture"}, func(string) (uint64, error) { probes.Add(1); close(entered); <-release; return 1024, nil })
	<-entered
	guarded := WithMonitor(context.Background(), monitor)
	for range 10000 {
		if !errors.Is(Check(guarded), ErrLimited) {
			t.Fatal("pending probe accepted work")
		}
	}
	if probes.Load() != 1 {
		t.Fatal("requests spawned filesystem probes", probes.Load())
	}
	cancel()
	close(release)
	<-monitor.done
}

func TestFilesystemHeadroomCountsOperatorAvailableBlocksAndBoundsArithmetic(t *testing.T) {
	for _, test := range []struct {
		status unix.Statfs_t
		want   uint64
		fails  bool
	}{
		{unix.Statfs_t{Bsize: 4096, Bavail: 65536}, 256, false},
		{unix.Statfs_t{Bsize: 4096, Bavail: 0}, 0, false},
		{unix.Statfs_t{Bsize: 0, Bavail: 100}, 0, true},
		{unix.Statfs_t{Bsize: -1, Bavail: 100}, 0, true},
		{unix.Statfs_t{Bsize: 4096, Bavail: math.MaxUint64}, math.MaxUint64 >> 20, false},
	} {
		got, err := availableFromStat(test.status)
		if got != test.want || (err != nil) != test.fails {
			t.Fatal("free-space arithmetic changed", got, err)
		}
	}
	root := t.TempDir()
	existing, err := availableMiB(root)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := availableMiB(filepath.Join(root, "not-created", "subdirectory"))
	if err != nil || parent == 0 || existing == 0 {
		t.Fatal("bare install could not probe its destination volume", parent, existing, err)
	}
	if _, err := availableMiB("\x00"); !errors.Is(err, ErrLimited) {
		t.Fatal("filesystem error disclosed or ignored", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	monitor := Watch(ctx, 1, root)
	awaitSample(t, monitor)
	guarded := WithMonitor(ctx, monitor)
	if err := RequireSpace(guarded, root, 0); err != nil {
		t.Fatal(err)
	}
	if err := RequireSpace(guarded, root, 1); err != nil {
		t.Fatal(err)
	}
	if err := RequireSpace(guarded, root, math.MaxUint64); !errors.Is(err, ErrLimited) {
		t.Fatal("unbounded staging accepted", err)
	}
	if err := RequireSpace(guarded, "\x00", 0); !errors.Is(err, ErrLimited) {
		t.Fatal(err)
	}
	if err := RequireSpace(context.Background(), "\x00", math.MaxUint64); err != nil {
		t.Fatal("unguarded CLI changed", err)
	}
	disabled := WithMonitor(context.Background(), Watch(context.Background(), 0))
	if err := RequireSpace(disabled, "\x00", math.MaxUint64); err != nil {
		t.Fatal("explicit disable ignored", err)
	}
	cancel()
	<-monitor.done
	if err := RequireSpace(guarded, root, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestOfflineSpacePreflightPreservesCancellationEvenWhenReserveIsDisabled(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errors.New("operator stopped the update"))
	for _, reserve := range []uint32{0, 256} {
		if err := RequireSpaceWithReserve(ctx, "\x00", math.MaxUint64, reserve); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled preflight with reserve %d proceeded or inspected storage: %v", reserve, err)
		}
	}
}

type staticCapacity State

func (state staticCapacity) State() State { return State(state) }

func TestCapacityContextPortsRejectUnknownStateAndPreserveIndependentCallers(t *testing.T) {
	ctx := context.Background()
	if WithMonitor(ctx, nil) != ctx || Inherit(ctx, nil) != ctx {
		t.Fatal("absent provider changed context")
	}
	denied := WithMonitor(ctx, staticCapacity{Known: false, MinimumMiB: 256})
	if !errors.Is(Check(denied), ErrLimited) {
		t.Fatal("unknown state accepted work")
	}
	inherited := Inherit(denied, ctx)
	if !errors.Is(Check(inherited), ErrLimited) {
		t.Fatal("inheritance erased an existing guard")
	}
	var monitor *Monitor
	if state := monitor.State(); !state.Known || state.Limited {
		t.Fatal("nil monitor changed optional behavior", state)
	}
}

func TestBoundedTransfersCheckTheActualVolumeAndPreserveIOErrors(t *testing.T) {
	root := t.TempDir()
	guard := staticCapacity{Known: true, MinimumMiB: 256}
	ctx := WithMonitor(context.Background(), guard)
	var output bytes.Buffer
	writer := &Writer{Context: ctx, Directory: root, Output: &output}
	if n, err := writer.Write([]byte("data")); n != 4 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := writer.Write([]byte("more")); n != 4 || err != nil {
		t.Fatal(n, err)
	}
	reader := &Reader{Context: ctx, Directory: root, Input: bytes.NewReader(output.Bytes())}
	actual, err := io.ReadAll(reader)
	if err != nil || string(actual) != "datamore" {
		t.Fatal(string(actual), err)
	}
	var empty [0]byte
	if n, err := reader.Read(empty[:]); n != 0 || err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(n, err)
	}
	if n, err := writer.Write(nil); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	unavailable := &Writer{Context: ctx, Directory: "\x00", Output: &output}
	if n, err := unavailable.Write([]byte("never written")); n != 0 || !errors.Is(err, ErrLimited) {
		t.Fatal(n, err)
	}
	unread := &Reader{Context: ctx, Directory: "\x00", Input: bytes.NewReader([]byte("never consumed"))}
	if n, err := unread.Read(make([]byte, 4)); n != 0 || !errors.Is(err, ErrLimited) {
		t.Fatal(n, err)
	}
	failure := errors.New("fixture I/O failed")
	failedWriter := &Writer{Context: ctx, Directory: root, Output: transferFailure{failure}}
	if _, err := failedWriter.Write([]byte("data")); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	failedReader := &Reader{Context: ctx, Directory: root, Input: transferFailure{failure}}
	if _, err := failedReader.Read(make([]byte, 4)); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if _, err := availableFromStat(unix.Statfs_t{Bsize: 4096, Bavail: 65536, Files: 100, Ffree: 0}); !errors.Is(err, ErrLimited) {
		t.Fatal("exhausted inodes accepted", err)
	}
}

type transferFailure struct{ err error }

func (failure transferFailure) Read([]byte) (int, error)  { return 0, failure.err }
func (failure transferFailure) Write([]byte) (int, error) { return 0, failure.err }

func TestTransferCancellationStopsWithinItsAlreadyGrantedWindow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var output bytes.Buffer
	writer := &Writer{Context: ctx, Output: &output}
	reader := &Reader{Context: ctx, Input: bytes.NewBufferString("remaining")}
	if _, err := writer.Write([]byte("accepted")); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := writer.Write([]byte("late")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := reader.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if output.String() != "accepted" {
		t.Fatal("cancellation changed durable bytes")
	}
}
