package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"piped/internal/httpserver"
)

func TestEntryPointErrorsExitWithoutCreatingDeploymentFiles(t *testing.T) {
	buildContext, cancelBuild := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancelBuild()
	directory := t.TempDir()
	binary := filepath.Join(directory, "piped")
	args := []string{"build", "-buildvcs=false", "-o", binary}
	if httpserver.DevelopmentBuild {
		args = append(args, "-tags", "development")
	}
	if mode := testing.CoverMode(); mode != "" {
		args = append(args, "-cover", "-covermode="+mode)
	}
	args = append(args, ".")
	build := exec.CommandContext(buildContext, "go", args...)
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build entrypoint fixture: %v\n%s", err, output)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "unsupported-command")
	command.Dir = directory
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("invalid command did not exit 1: %v", err)
	}
	if stdout.Len() != 0 || !bytes.Contains(stderr.Bytes(), []byte("piped: unknown command")) {
		t.Fatalf("invalid command did not report a useful error: stdout=%q stderr=%q", stdout.Bytes(), stderr.Bytes())
	}
	for _, name := range []string{".env", "data"} {
		if _, err := os.Stat(filepath.Join(directory, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid command created deployment state: %s (%v)", name, err)
		}
	}
}
