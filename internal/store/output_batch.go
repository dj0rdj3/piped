package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

type outputPacket struct {
	ctx  context.Context
	run  string
	host string
	data []byte
	done chan error
	err  error
}

// Callers wait for a known durable result. Bounded group commits amortize fsync
// across active hosts without changing FULL durability, cursor order or the rule
// that output must finish persisting before a host can complete.
type outputBatcher struct {
	store    *Store
	mu       sync.Mutex
	closed   bool
	senders  sync.WaitGroup
	stopping chan struct{}
	queue    chan *outputPacket
	done     chan struct{}
}

func newOutputBatcher(store *Store) *outputBatcher {
	batcher := &outputBatcher{store: store, stopping: make(chan struct{}), queue: make(chan *outputPacket, 1024), done: make(chan struct{})}
	go batcher.run()
	return batcher
}

func (batcher *outputBatcher) append(ctx context.Context, run, host string, data []byte) error {
	batcher.mu.Lock()
	if batcher.closed {
		batcher.mu.Unlock()
		return ErrExecutionOwnershipLost
	}
	batcher.senders.Add(1)
	batcher.mu.Unlock()
	packet := &outputPacket{ctx: ctx, run: run, host: host, data: data, done: make(chan error, 1)}
	var err error
	queued := false
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case <-batcher.stopping:
		err = ErrExecutionOwnershipLost
	case batcher.queue <- packet:
		queued = true
	}
	batcher.senders.Done()
	if !queued {
		return err
	}
	// Once admitted, never race completion against a later cancellation. The
	// worker must acknowledge commit or failure before the buffer can be reused.
	return <-packet.done
}

func (batcher *outputBatcher) close() {
	batcher.mu.Lock()
	if batcher.closed {
		batcher.mu.Unlock()
		<-batcher.done
		return
	}
	batcher.closed = true
	close(batcher.stopping)
	batcher.mu.Unlock()
	batcher.senders.Wait()
	close(batcher.queue)
	<-batcher.done
}

func (batcher *outputBatcher) run() {
	defer close(batcher.done)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var carry *outputPacket
	for {
		first := carry
		carry = nil
		if first == nil {
			var open bool
			first, open = <-batcher.queue
			if !open {
				return
			}
		}
		packets := []*outputPacket{first}
		size := len(first.data)
		urgent := size == MaxOutputBatchBytes
		timer.Reset(50 * time.Millisecond)
	gather:
		for len(packets) < 256 && size < 256*1024 {
			var next *outputPacket
			var open bool
			if urgent {
				select {
				case next, open = <-batcher.queue:
				default:
					break gather
				}
			} else {
				select {
				case next, open = <-batcher.queue:
				case <-timer.C:
					break gather
				}
			}
			if !open {
				break
			}
			if size+len(next.data) > 256*1024 {
				carry = next
				break
			}
			packets = append(packets, next)
			size += len(next.data)
			urgent = urgent || len(next.data) == MaxOutputBatchBytes
		}
		timer.Stop()
		batcher.store.commitOutputPackets(packets)
	}
}

func (s *Store) commitOutputPackets(packets []*outputPacket) {
	active := make([]*outputPacket, 0, len(packets))
	for _, packet := range packets {
		if err := packet.ctx.Err(); err != nil {
			packet.err = err
		} else {
			active = append(active, packet)
		}
	}
	if len(active) > 0 {
		if err := s.writeOutputPackets(active); err != nil {
			for _, packet := range active {
				if packet.err == nil {
					packet.err = err
				}
			}
		}
	}
	for _, packet := range packets {
		packet.done <- packet.err
	}
}

type outputHost struct{ run, host string }

func (s *Store) writeOutputPackets(packets []*outputPacket) error {
	ctx := packets[0].ctx
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	conditions := make([]string, 0, len(packets))
	args := make([]any, 0, 2*len(packets))
	seen := map[outputHost]bool{}
	for _, packet := range packets {
		host := outputHost{packet.run, packet.host}
		if !seen[host] {
			seen[host] = true
			conditions = append(conditions, "(run_id = ? AND host_id = ?)")
			args = append(args, packet.run, packet.host)
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT run_id, host_id, finished_at FROM run_hosts WHERE "+strings.Join(conditions, " OR "), args...)
	if err != nil {
		return err
	}
	finished := map[outputHost]int64{}
	for rows.Next() {
		var host outputHost
		var at int64
		if err := rows.Scan(&host.run, &host.host, &at); err != nil {
			_ = rows.Close()
			return err
		}
		finished[host] = at
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	values := []string{}
	args = args[:0]
	runs := map[string]bool{}
	for _, packet := range packets {
		at, exists := finished[outputHost{packet.run, packet.host}]
		if !exists {
			packet.err = ErrNotFound
			continue
		}
		if at != 0 {
			packet.err = errors.New("cannot append output to a finished host")
			continue
		}
		data := packet.data
		for len(data) > 0 {
			size := min(len(data), 4096)
			values = append(values, "(?, ?, ?)")
			args = append(args, packet.run, packet.host, data[:size])
			data = data[size:]
		}
		runs[packet.run] = true
	}
	if len(values) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO run_output(run_id, host_id, data) VALUES "+strings.Join(values, ","), args...); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for run := range runs {
		s.notifyRun(run)
	}
	return nil
}
