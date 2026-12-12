package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestNativeServerDrainsWhenItsSupervisorIsKilled(t *testing.T) {
	directory := privateDirectory(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	parent := exec.CommandContext(ctx, executable, "-test.run=^TestNativeParentDeathFixture$")
	parent.WaitDelay = 250 * time.Millisecond
	parent.Env = append(os.Environ(), "PIPED_TEST_PARENT_DEATH=parent", "PIPED_TEST_PARENT_DIRECTORY="+directory)
	var logs bytes.Buffer
	parent.Stdout = &logs
	parent.Stderr = &logs
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- parent.Wait() }()
	joined := false
	defer func() {
		if !joined {
			_ = parent.Process.Kill()
			<-done
		}
	}()
	var child struct {
		PID    int
		Parent int
	}
	if err := waitReady(ctx, func() bool {
		data, err := os.ReadFile(filepath.Join(directory, "ready.json"))
		return err == nil && json.Unmarshal(data, &child) == nil
	}); err != nil {
		t.Fatal("child did not start", err)
	}
	if child.Parent != parent.Process.Pid {
		t.Fatal("fixture child belongs to another parent", child)
	}
	pidfd, err := unix.PidfdOpen(child.PID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pidfd)
	defer func() { _ = unix.PidfdSendSignal(pidfd, unix.SIGKILL, nil, 0) }()
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-done
	joined = true
	// SIGTERM must allow the child's pending durable write to finish. The test
	// never signals the child: only the kernel's parent-death policy can do so.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(filepath.Join(directory, "drained"))
		if err == nil && string(data) == "committed after SIGTERM" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("server survived supervisor death or lost its graceful drain", logs.String())
}

func TestNativeParentDeathFixture(t *testing.T) {
	mode := os.Getenv("PIPED_TEST_PARENT_DEATH")
	if mode == "" {
		return
	}
	directory := os.Getenv("PIPED_TEST_PARENT_DIRECTORY")
	if mode == "child" {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		defer signal.Stop(signals)
		data, _ := json.Marshal(map[string]int{"PID": os.Getpid(), "Parent": os.Getppid()})
		if err := os.WriteFile(filepath.Join(directory, "ready.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		<-signals
		time.Sleep(50 * time.Millisecond)
		if err := writeExclusive(filepath.Join(directory, "drained"), []byte("committed after SIGTERM"), 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if mode != "parent" {
		t.Fatal("invalid fixture mode", mode)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	target := &nativeDeployment{binary: executable, pending: filepath.Join(directory, "piped.update-pending"), args: []string{"-test.run=^TestNativeParentDeathFixture$"}, env: append(os.Environ(), "PIPED_TEST_PARENT_DEATH=child")}
	if err := target.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "parent.pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	<-target.done
	if _, err := os.Stat(filepath.Join(directory, "drained")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("child exited while supervisor was still alive", err)
	}
	t.Fatal("child exited unexpectedly")
}
