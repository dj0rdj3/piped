package update

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativeRecoveryRetainsItsBackupAndCanBeRepeated(t *testing.T) {
	n := nativeFixture(t)
	original, err := os.ReadFile(n.binary)
	if err != nil {
		t.Fatal(err)
	}
	stageFixture(t, n, "v1.0.1", strings.Repeat("a", 64))
	if err := n.Prepare(preparedFixtureContext(t, context.Background(), n, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	if err := n.Replace(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := n.restore(context.Background()); err != nil {
			t.Fatal("repeated recovery failed", err)
		}
		backup, err := os.ReadFile(n.previous)
		if err != nil || !bytes.Equal(backup, original) {
			t.Fatal("recovery consumed its only backup before readiness", err)
		}
		installed, err := os.ReadFile(n.binary)
		if err != nil || !bytes.Equal(installed, original) {
			t.Fatal("recovery did not restore exact bytes", err)
		}
		if _, err := os.Lstat(n.staged); !os.IsNotExist(err) {
			t.Fatal("recovery left an occupied staging path", err)
		}
		if err := os.WriteFile(n.pending, []byte("interrupted recovery"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUpdaterRejectsCancelledAndClosedAdmission(t *testing.T) {
	for _, scenario := range []string{"cancelled", "closed"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := &deploymentFixture{}
			agent := newTestAgent(t, fixture)
			agent.status.Available = Release{Version: "v1.0.1"}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if scenario == "closed" {
				if err := agent.serveTarget(ctx, privateDirectory(t), func() error { return nil }); err != nil {
					t.Fatal(err)
				}
				ctx = context.Background()
			}
			accepted := agent.start(ctx, "v1.0.1")
			agent.wg.Wait()
			if accepted {
				t.Fatal("shutdown admitted a new privileged update", scenario)
			}
		})
	}
}

func TestNativeRecoveryRenameFailureRetainsBackup(t *testing.T) {
	n := nativeFixture(t)
	if err := os.Link(n.binary, n.previous); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(n.binary); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(n.binary, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.binary, "keep"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := n.restore(context.Background()); err == nil {
		t.Fatal("occupied installation directory was replaced")
	}
	if _, err := os.Stat(n.previous); err != nil {
		t.Fatal("failed recovery lost its backup", err)
	}
}

func TestNativeMetadataOutputIsBoundedAndValidated(t *testing.T) {
	var output metadataOutput
	if n, err := output.Write(bytes.Repeat([]byte("x"), 4096)); err != nil || n != 4096 {
		t.Fatal("valid metadata boundary rejected", n, err)
	}
	if n, err := output.Write([]byte("x")); err == nil || n != 0 || output.buffer.Len() != 4096 {
		t.Fatal("metadata writer exceeded its bound", n, err)
	}
	for _, scenario := range []string{"boundary", "oversized", "invalid hex"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "candidate")
			schema := strings.Repeat("a", 64)
			if scenario == "invalid hex" {
				schema = strings.Repeat("z", 64)
			}
			data := `{"version":"v1.0.0","schema":"` + schema + `"}`
			data += strings.Repeat(" ", 4096-len(data))
			if scenario == "oversized" {
				data += " "
			}
			if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s' '"+data+"'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			metadata, err := binaryMetadata(ctx, path)
			if scenario == "boundary" {
				if err != nil || metadata.Version != "v1.0.0" {
					t.Fatal("bounded valid metadata was rejected", metadata, err)
				}
			} else if err == nil {
				t.Fatal("invalid metadata was accepted", scenario)
			}
		})
	}
}
