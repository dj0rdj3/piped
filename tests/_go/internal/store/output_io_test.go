package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Measure actual FULL-synchronous SQLite commits. Timing is evidence, not a
// performance oracle: a fast filesystem can make coalescing slower in wall time.
func TestOutputCommitMeasurementPreservesEveryAcknowledgedPacket(t *testing.T) {
	reportPath := os.Getenv("PIPED_OUTPUT_IO_REPORT")
	if reportPath == "" {
		t.Skip("explicit local durable-I/O measurement")
	}
	if err := os.MkdirAll(filepath.Dir(reportPath), 0700); err != nil {
		t.Fatal(err)
	}
	storage, err := os.MkdirTemp(filepath.Dir(reportPath), ".capacity-io-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(storage); err != nil {
			t.Error(err)
		}
	})
	// Place measured SQLite files on the selected report filesystem, rather
	// than silently benchmarking /tmp when it is backed by RAM.
	t.Setenv("TMPDIR", storage)
	type measurement struct {
		Mode                   string `json:"mode"`
		Packets                int    `json:"packets"`
		Commits                int    `json:"commits"`
		SimulatedCommitDelayMS int64  `json:"simulated_commit_delay_ms"`
		ElapsedMilliseconds    int64  `json:"elapsed_ms"`
	}
	var results []measurement
	for _, delay := range []time.Duration{0, 10 * time.Millisecond} {
		for _, grouped := range []bool{false, true} {
			t.Run(fmt.Sprintf("grouped=%v/delay=%s", grouped, delay), func(t *testing.T) {
				db, actor, owner, ctx := claimedOutputFixture(t)
				original := db.db.DB
				fault := &storageFault{commitDelay: delay}
				pool := sql.OpenDB(faultConnector{driver: original.Driver(), dsn: db.sqliteDSN, fault: fault})
				pool.SetMaxOpenConns(1)
				db.db.DB = pool
				defer func() { db.db.DB = original; pool.Close() }()
				if !grouped {
					ctx = context.Background()
				}
				ready := make(chan struct{})
				errors := make(chan error, 100)
				start := time.Now()
				for index := range 100 {
					go func() {
						<-ready
						errors <- db.AppendOutput(ctx, "archive", "host", []byte(fmt.Sprintf("durable-packet-%03d\n", index)))
					}()
				}
				close(ready)
				for range 100 {
					if err := <-errors; err != nil {
						t.Fatal(err)
					}
				}
				elapsed := time.Since(start)
				fault.mu.Lock()
				commits := 0
				for _, point := range fault.points {
					if point == "commit" {
						commits++
					}
				}
				fault.mu.Unlock()
				if (!grouped && commits != 100) || (grouped && (commits < 1 || commits > 10)) {
					t.Fatalf("unexpected durable commits: grouped=%v commits=%d", grouped, commits)
				}
				chunks := readAllOutput(t, db, actor)
				if len(chunks) != 100 {
					t.Fatal("acknowledged output lost", len(chunks))
				}
				seen := map[string]bool{}
				for _, chunk := range chunks {
					value := string(chunk.Data)
					if seen[value] {
						t.Fatal("packet replayed")
					}
					seen[value] = true
				}
				for index := range 100 {
					if !seen[fmt.Sprintf("durable-packet-%03d\n", index)] {
						t.Fatal("packet changed", index)
					}
				}
				// Drain the owner while the instrumented connection is still available.
				if err := owner.Close(); err != nil {
					t.Fatal(err)
				}
				mode := "one commit per packet"
				if grouped {
					mode = "bounded group commits"
				}
				results = append(results, measurement{mode, 100, commits, delay.Milliseconds(), elapsed.Milliseconds()})
			})
		}
	}
	if t.Failed() {
		return
	}
	report := struct {
		Description  string        `json:"description"`
		Measurements []measurement `json:"measurements"`
	}{"Actual SQLite synchronous=FULL on private storage beside the report; simulated delay is explicit; no physical SSD/HDD model claim", results}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(reportPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reportPath, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "durable-packet") {
		t.Fatal("output leaked into measurement report")
	}
}
