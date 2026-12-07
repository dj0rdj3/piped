package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativeShutdownWaitIsBoundedAndKeepsTheRunningProcessOnFailure(t *testing.T) {
	n := nativeFixture(t)
	ready := filepath.Join(filepath.Dir(n.binary), "ready")
	script := "#!/bin/sh\ntrap '' TERM\nprintf ready > '" + ready + "'\nwhile :; do sleep 0.02; done\n"
	if err := os.WriteFile(n.binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if n.process != nil {
			_ = n.process.Process.Kill()
			<-n.done
			n.process = nil
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := waitReady(ctx, func() bool { _, err := os.Stat(ready); return err == nil }); err != nil {
		t.Fatal("shutdown fixture did not install its signal handler", err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if err := n.Stop(ctx); !errors.Is(err, context.Canceled) || n.process == nil {
		t.Fatal("cancelled shutdown replaced the process", err)
	}
	bounded, stop := context.WithTimeout(context.Background(), 48*time.Second)
	defer stop()
	if err := n.Stop(bounded); err == nil || !strings.Contains(err.Error(), "graceful shutdown") || n.process == nil {
		t.Fatal("shutdown wait did not fail closed", err)
	}
	if _, err := os.Stat(n.binary); err != nil {
		t.Fatal("failed shutdown removed current executable", err)
	}
}

func TestSupervisorWatchesAHealthyChildWithoutStoppingIt(t *testing.T) {
	n := nativeFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 1100*time.Millisecond)
	defer cancel()
	if err := newAgent(n, "").runNative(ctx, privateDirectory(t), n); err != nil {
		t.Fatal(err)
	}
}
