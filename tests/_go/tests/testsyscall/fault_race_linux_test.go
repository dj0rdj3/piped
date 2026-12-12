//go:build linux && race

package testsyscall

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFaultHelpersRetainRaceDetectionWithoutPerProcessExitSleep(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRaceDetectorParentFixture$")
	command.Env = append(os.Environ(), "PIPED_TEST_RACE_CONTRACT=1", "GORACE=halt_on_error=1 exitcode=77 log_path=stderr")
	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "WARNING: DATA RACE") || !strings.Contains(string(output), "exit status 77") || !strings.Contains(string(output), "kernel fault contract expected race failed") {
		t.Fatalf("fault helper hid a detected race or discarded detector options: %v: %s", err, output)
	}
}

func TestRaceDetectorParentFixture(t *testing.T) {
	if os.Getenv("PIPED_TEST_RACE_CONTRACT") != "1" {
		return
	}
	Run(t, "TestRaceDetectorChildFixture", "expected race")
}

func TestRaceDetectorChildFixture(t *testing.T) {
	if os.Getenv("PIPED_TEST_RACE_CONTRACT") != "1" || os.Getenv("PIPED_TEST_SYSCALL_FAULT") != "expected race" {
		return
	}
	if os.Getenv("GORACE") != "halt_on_error=1 exitcode=77 log_path=stderr atexit_sleep_ms=0" {
		t.Fatal("fault helper changed race detector options or retained per-process exit sleep")
	}
	// Intentionally racy only in this explicitly selected disposable process.
	// Both workers join, so every conflicting access occurs before process exit.
	var shared int
	start := make(chan struct{})
	var workers sync.WaitGroup
	workers.Add(2)
	for range 2 {
		go func() {
			defer workers.Done()
			<-start
			for range 1000 {
				shared++
			}
		}()
	}
	close(start)
	workers.Wait()
	t.Log("controlled conflicting accesses completed", shared)
}
