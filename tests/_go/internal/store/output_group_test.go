package store

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func claimedOutputFixture(t *testing.T) (*Store, Actor, *ExecutionOwner, context.Context) {
	t.Helper()
	db, actor := archiveFixture(t)
	owner, err := db.AcquireExecutionOwner(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := owner.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := owner.Claim(context.Background()); err != nil {
		t.Fatal(err)
	}
	return db, actor, owner, owner.Context(context.Background())
}

func TestOwnedOutputGroupsConcurrentHostsWithoutAcknowledgingUncommittedBytes(t *testing.T) {
	db, actor, owner, ctx := claimedOutputFixture(t)
	const writers = 100
	// A real open write transaction prevents any output commit. Callers cannot
	// return success or notify readers while it is held.
	barrier, err := db.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			barrier.Rollback()
		}
	}()
	changed, stop := db.WatchRun("archive")
	defer stop()
	ready := make(chan struct{})
	results := make(chan error, writers)
	for index := range writers {
		go func() {
			<-ready
			results <- db.AppendOutput(ctx, "archive", "host", []byte(fmt.Sprintf("packet-%03d\n", index)))
		}()
	}
	close(ready)
	time.Sleep(100 * time.Millisecond)
	if len(results) != 0 || len(changed) != 0 {
		t.Fatal("acknowledged or notified output before commit")
	}
	if err := barrier.Rollback(); err != nil {
		t.Fatal(err)
	}
	released = true
	for range writers {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	chunks := readAllOutput(t, db, actor)
	if len(chunks) != writers {
		t.Fatalf("lost output chunks: %d", len(chunks))
	}
	seen := map[string]bool{}
	for _, chunk := range chunks {
		value := string(chunk.Data)
		if seen[value] {
			t.Fatal("replayed output", value)
		}
		seen[value] = true
	}
	for index := range writers {
		if !seen[fmt.Sprintf("packet-%03d\n", index)] {
			t.Fatal("missing packet", index)
		}
	}
	if owner.output == nil {
		t.Fatal("claimed output did not use group persistence")
	}
	if len(changed) != 1 {
		t.Fatal("committed output did not coalesce notification")
	}
	for round := range 4 {
		block := bytes.Repeat([]byte{byte(round)}, 65536)
		if err := db.AppendOutput(ctx, "archive", "host", block); err != nil {
			t.Fatal(err)
		}
	}
	chunks = readAllOutput(t, db, actor)
	for round := range 4 {
		for _, chunk := range chunks[writers+round*16 : writers+(round+1)*16] {
			if !bytes.Equal(chunk.Data, bytes.Repeat([]byte{byte(round)}, 4096)) {
				t.Fatal("bulk output ordering changed")
			}
		}
	}
	if err := db.SetRunHost(ctx, "archive", "host", "succeeded", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendOutput(ctx, "archive", "host", []byte("late")); err == nil {
		t.Fatal("appended to completed host")
	}
}

func TestOutputBatchSeparatesMissingFinishedAndCancelledHosts(t *testing.T) {
	db, actor, _, ctx := claimedOutputFixture(t)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	packets := []*outputPacket{
		{ctx: ctx, run: "archive", host: "host", data: []byte("durable"), done: make(chan error, 1)},
		{ctx: ctx, run: "missing", host: "host", data: []byte("missing"), done: make(chan error, 1)},
		{ctx: cancelled, run: "archive", host: "host", data: []byte("cancelled"), done: make(chan error, 1)},
	}
	db.commitOutputPackets(packets)
	if err := <-packets[0].done; err != nil {
		t.Fatal(err)
	}
	if err := <-packets[1].done; !errors.Is(err, ErrNotFound) {
		t.Fatal("missing host did not remain isolated", err)
	}
	if err := <-packets[2].done; !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled packet acknowledged", err)
	}
	chunks := readAllOutput(t, db, actor)
	if len(chunks) != 1 || string(chunks[0].Data) != "durable" {
		t.Fatal("invalid packet leaked into commit", chunks)
	}
	if err := db.SetRunHost(ctx, "archive", "host", "succeeded", "", nil); err != nil {
		t.Fatal(err)
	}
	packet := &outputPacket{ctx: ctx, run: "archive", host: "host", data: []byte("finished"), done: make(chan error, 1)}
	db.commitOutputPackets([]*outputPacket{packet})
	if err := <-packet.done; err == nil {
		t.Fatal("completed host accepted late output")
	}
}

func TestOutputGroupReportsStorageFailuresWithoutRetryOrNotifications(t *testing.T) {
	const queryPrefix = "SELECT run_id, host_id, finished_at"
	for _, mode := range []string{"begin", "query", "scan", "read", "close", "insert", "commit"} {
		t.Run(mode, func(t *testing.T) {
			failure := errors.New("fixture storage failure")
			p := &protocolFixture{response: func(q string) []driver.Value {
				if strings.HasPrefix(q, queryPrefix) {
					if mode == "scan" {
						return []driver.Value{"run", "host", "invalid-time"}
					}
					return []driver.Value{"run", "host", int64(0)}
				}
				return []driver.Value{int64(1)}
			}}
			reached := false
			p.failure = func(operation string) error {
				if mode == "begin" && operation == "begin" || mode == "query" && strings.HasPrefix(operation, queryPrefix) || mode == "insert" && strings.HasPrefix(operation, "INSERT INTO run_output") || mode == "commit" && operation == "commit" {
					reached = true
					return failure
				}
				return nil
			}
			p.rowFailure = func(q string, next bool) error {
				if strings.HasPrefix(q, queryPrefix) && (mode == "read" && next || mode == "close" && !next) {
					reached = true
					return failure
				}
				return nil
			}
			db := protocolStore(t, "sqlite", p)
			changed, stop := db.WatchRun("run")
			defer stop()
			packet := &outputPacket{ctx: context.Background(), run: "run", host: "host", data: []byte("data"), done: make(chan error, 1)}
			db.commitOutputPackets([]*outputPacket{packet})
			if err := <-packet.done; err == nil {
				t.Fatal("failed commit acknowledged")
			}
			if mode != "scan" && !reached {
				t.Fatal("fault boundary was not reached")
			}
			if len(changed) != 0 {
				t.Fatal("notified uncommitted output")
			}
			commits := 0
			for _, call := range p.calls {
				if call == "commit" {
					commits++
				}
			}
			if commits > 1 {
				t.Fatal("uncertain transaction was replayed")
			}
		})
	}
}

func TestOwnedOutputRejectsForeignUnclaimedAndClosedGenerations(t *testing.T) {
	db, _, owner, ctx := claimedOutputFixture(t)
	other := openTest(t)
	if err := other.AppendOutput(ctx, "archive", "host", []byte("foreign")); !errors.Is(err, ErrExecutionOwnershipLost) {
		t.Fatal("foreign owner accepted", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendOutput(ctx, "archive", "host", []byte("closed")); !errors.Is(err, ErrExecutionOwnershipLost) {
		t.Fatal("closed owner accepted", err)
	}
	owner2, err := db.AcquireExecutionOwner(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer owner2.Close()
	if err := db.AppendOutput(owner2.Context(context.Background()), "archive", "host", []byte("unclaimed")); !errors.Is(err, ErrExecutionOwnershipLost) {
		t.Fatal("unclaimed owner accepted", err)
	}
}

func TestOutputQueueShutdownJoinsAcceptedPacketsAndRejectsLaterWriters(t *testing.T) {
	db, _, owner, ctx := claimedOutputFixture(t)
	// Initialize lazily, then race bounded writes against ownership shutdown.
	if err := db.AppendOutput(ctx, "archive", "host", []byte("initial")); err != nil {
		t.Fatal(err)
	}
	batcher := owner.output
	var writers sync.WaitGroup
	for range 100 {
		writers.Go(func() {
			err := batcher.append(ctx, "archive", "host", []byte("pending"))
			if err != nil && !errors.Is(err, ErrExecutionOwnershipLost) {
				t.Error(err)
			}
		})
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	writers.Wait()
	batcher.close()
	if err := batcher.append(ctx, "archive", "host", []byte("late")); !errors.Is(err, ErrExecutionOwnershipLost) {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	independent := newOutputBatcher(db)
	defer independent.close()
	if err := independent.append(cancelled, "archive", "host", []byte("cancelled")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestConcurrentSmallOutputUsesAtMostTenDurableCommitsForOneHundredPackets(t *testing.T) {
	p := &protocolFixture{response: func(query string) []driver.Value {
		if strings.HasPrefix(query, "SELECT token FROM") {
			return []driver.Value{"owned"}
		}
		if strings.HasPrefix(query, "SELECT run_id, host_id") {
			return []driver.Value{"run", "host", int64(0)}
		}
		return []driver.Value{int64(0)}
	}}
	db := protocolStore(t, "sqlite", p)
	owner := &ExecutionOwner{database: db.db, token: "owned", lost: make(chan struct{}), release: func() error { return nil }}
	owner.claimed.Store(true)
	defer owner.Close()
	ctx := owner.Context(context.Background())
	ready := make(chan struct{})
	results := make(chan error, 100)
	for range 100 {
		go func() { <-ready; results <- db.AppendOutput(ctx, "run", "host", []byte("small prompt")) }()
	}
	close(ready)
	for range 100 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	commits := 0
	p.mu.Lock()
	for _, call := range p.calls {
		if call == "commit" {
			commits++
		}
	}
	p.mu.Unlock()
	if commits < 1 || commits > 10 {
		t.Fatalf("small concurrent prompts caused %d durable commits; expected at most 10", commits)
	}
}

func TestOutputGroupBoundsBytesAndPacketCountAcrossBatchBoundaries(t *testing.T) {
	for _, mode := range []string{"bytes", "packets"} {
		t.Run(mode, func(t *testing.T) {
			p := &protocolFixture{response: func(string) []driver.Value { return []driver.Value{"run", "host", int64(0)} }}
			db := protocolStore(t, "sqlite", p)
			batcher := &outputBatcher{store: db, stopping: make(chan struct{}), queue: make(chan *outputPacket, 1024), done: make(chan struct{})}
			packets := 300
			if mode == "bytes" {
				packets = 5
			}
			for index := range packets {
				data := []byte("x")
				if mode == "bytes" && index > 0 {
					data = bytes.Repeat([]byte("b"), 65536)
				}
				batcher.queue <- &outputPacket{ctx: context.Background(), run: "run", host: "host", data: data, done: make(chan error, 1)}
			}
			close(batcher.queue)
			go batcher.run()
			<-batcher.done
			commits := 0
			for _, call := range p.calls {
				if call == "commit" {
					commits++
				}
			}
			if commits != 2 {
				t.Fatalf("unbounded group or missing carry: %s produced %d commits", mode, commits)
			}
		})
	}
}

func TestOutputQueueCloseUnblocksWaitingSendersAndDrainsAdmittedPackets(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	p := &protocolFixture{response: func(string) []driver.Value { return []driver.Value{"run", "host", int64(0)} }, failure: func(operation string) error {
		if operation == "commit" {
			once.Do(func() { close(entered); <-release })
		}
		return nil
	}}
	db := protocolStore(t, "sqlite", p)
	batcher := newOutputBatcher(db)
	first := make(chan error, 1)
	go func() { first <- batcher.append(context.Background(), "run", "host", bytes.Repeat([]byte("b"), 65536)) }()
	<-entered
	for range 1024 {
		batcher.queue <- &outputPacket{ctx: context.Background(), run: "run", host: "host", data: []byte("queued"), done: make(chan error, 1)}
	}
	blocked := make(chan error, 1)
	go func() { blocked <- batcher.append(context.Background(), "run", "host", []byte("waiting")) }()
	time.Sleep(10 * time.Millisecond)
	stopped := make(chan struct{})
	go func() { batcher.close(); close(stopped) }()
	if err := <-blocked; !errors.Is(err, ErrExecutionOwnershipLost) {
		t.Fatal("waiting sender did not stop", err)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("shutdown lost an admitted packet acknowledgement")
	}
}
