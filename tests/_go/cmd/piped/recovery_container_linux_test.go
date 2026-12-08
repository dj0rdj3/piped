//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"piped/internal/auth"
	"piped/internal/config"
	"piped/internal/store"
)

const recoveryContainerPassphrase = "separate container recovery passphrase\n"

// A mount point cannot be replaced atomically. Exercise the documented child
// installation with a production binary, non-root UID and read-only rootfs.
func TestContainerBareRestoreAndEnvironmentOnlyStartup(t *testing.T) {
	if os.Getenv("PIPED_RECOVERY_CONTAINER_TESTS") != "1" {
		t.Skip("set PIPED_RECOVERY_CONTAINER_TESTS=1 and PIPED_RECOVERY_TEST_BINARY to a production binary")
	}
	binary := os.Getenv("PIPED_RECOVERY_TEST_BINARY")
	if binary == "" {
		t.Fatal("a production binary is required for the container recovery check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		uid, gid = 65532, 65532
	}
	imageContext := t.TempDir()
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imageContext, "piped"), data, 0755); err != nil {
		t.Fatal(err)
	}
	dockerfile := fmt.Sprintf("FROM scratch\nCOPY piped /piped\nUSER %d:%d\nENTRYPOINT [\"/piped\"]\n", uid, gid)
	if err := os.WriteFile(filepath.Join(imageContext, "Dockerfile"), []byte(dockerfile), 0600); err != nil {
		t.Fatal(err)
	}
	identity := make([]byte, 8)
	if _, err := rand.Read(identity); err != nil {
		t.Fatal(err)
	}
	name := "piped-recovery-check-" + hex.EncodeToString(identity)
	image := name + ":fixture"
	if output, err := recoveryDockerCommand(ctx, nil, "build", "--network", "none", "--tag", image, imageContext); err != nil {
		t.Fatalf("build isolated recovery image: %v: %s", err, output)
	}
	t.Cleanup(func() { cleanupRecoveryDocker(t, "image", "rm", image) })
	parent := filepath.Join(t.TempDir(), "data")
	backup := filepath.Join(t.TempDir(), "backup")
	for _, directory := range []string{parent, backup} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(backup, "installation.piped-backup")
	createContainerRecoveryArchive(t, archive)
	target := filepath.Join(backup, "target.env")
	if err := os.WriteFile(target, []byte("PIPED_DATABASE_DRIVER=sqlite\n"), 0600); err != nil {
		t.Fatal(err)
	}
	environmentFile := filepath.Join(backup, "runtime.env")
	if err := os.WriteFile(environmentFile, []byte("PIPED_LISTEN=127.0.0.1:9090\nPIPED_PUBLIC_URL=http://127.0.0.1:9090\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() == 0 {
		for _, filename := range []string{parent, backup, archive, target} {
			if err := os.Chown(filename, uid, gid); err != nil {
				t.Fatal(err)
			}
		}
	}
	arguments := []string{
		"run", "--rm", "--interactive", "--name", name,
		"--network", "none", "--read-only", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges=true",
		"--env", "PIPED_CONTAINER=1",
		"--env", "PIPED_ENV_FILE=/var/lib/piped/restored/.env",
		"--env-file", environmentFile,
		"--mount", "type=bind,src=" + parent + ",dst=/var/lib/piped",
		"--mount", "type=bind,src=" + backup + ",dst=/restore,readonly",
		image, "--restore", "/restore/installation.piped-backup",
		"--target-config", "/restore/target.env", "--passphrase-stdin",
	}
	stopped, logPath := startRecoveryContainer(t, ctx, name, arguments, strings.NewReader(recoveryContainerPassphrase))
	waitRecoveryContainer(t, ctx, name, stopped, logPath)
	selected := filepath.Join(parent, "restored", ".env")
	before, err := os.ReadFile(selected)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(before, []byte("PIPED_DATA_DIRECTORY=\"/var/lib/piped/restored\"")) || !bytes.Contains(before, []byte("PIPED_LISTEN=127.0.0.1:8080")) {
		t.Fatal("restore did not relocate its state or rewrote the fallback listener")
	}
	// This independent probe forces the archived port. If file values win over
	// environment for both server and health command, this must catch the defect.
	if _, err := recoveryDockerCommand(ctx, nil, "exec", "--env", "PIPED_LISTEN=127.0.0.1:8080", name, "/piped", "healthcheck"); err == nil {
		t.Fatal("container used the fallback listener instead of its environment")
	}
	output, err := recoveryDockerCommand(ctx, nil, "exec", name, "/piped", "database-version")
	if err != nil {
		t.Fatal("restored database inspection failed", err)
	}
	var version store.DatabaseVersion
	if err := json.Unmarshal(output, &version); err != nil || version.Driver != "sqlite" || version.Pending != 0 {
		t.Fatal("restored database history was invalid", err)
	}
	replacement := append([]string(nil), arguments...)
	for index, value := range replacement {
		if value == name {
			replacement[index] = name + "-rejected"
		}
	}
	t.Cleanup(func() { cleanupRecoveryDocker(t, "rm", "--force", name+"-rejected") })
	output, err = recoveryDockerCommand(ctx, strings.NewReader(recoveryContainerPassphrase), replacement...)
	if err == nil || !bytes.Contains(output, []byte("restore requires an absent or empty installation directory")) {
		t.Fatal("existing container installation was not refused before publication", err)
	}
	after, err := os.ReadFile(selected)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("rejected restore changed the running configuration", err)
	}
	if _, err := recoveryDockerCommand(ctx, nil, "exec", name, "/piped", "healthcheck"); err != nil {
		t.Fatal("rejected restore interrupted the running installation", err)
	}
	logs, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(logs, []byte(strings.TrimSpace(recoveryContainerPassphrase))) {
		t.Fatal("recovery passphrase entered container logs")
	}
	if _, err := recoveryDockerCommand(ctx, nil, "stop", "--time", "5", name); err != nil {
		t.Fatal(err)
	}
	// A subsequent normal start has no .env at all. Supply the preserved key and
	// data root through a private Docker env file, never secret argv values.
	var key string
	for _, line := range strings.Split(string(before), "\n") {
		if value, found := strings.CutPrefix(line, "PIPED_ENCRYPTION_KEY="); found {
			key = strings.Trim(value, "\"'")
		}
	}
	if key == "" {
		t.Fatal("restored fixture has no deployment key")
	}
	runtimeEnvironment := "PIPED_ENCRYPTION_KEY=" + key + "\nPIPED_DATA_DIRECTORY=/var/lib/piped/restored\nPIPED_LISTEN=127.0.0.1:9090\nPIPED_PUBLIC_URL=http://127.0.0.1:9090\n"
	if err := os.WriteFile(environmentFile, []byte(runtimeEnvironment), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(selected); err != nil {
		t.Fatal(err)
	}
	runtimeArguments := append([]string(nil), arguments[:slices.Index(arguments, image)+1]...)
	for index, value := range runtimeArguments {
		if value == name {
			runtimeArguments[index] = name + "-environment"
		}
	}
	runtimeArguments = append(runtimeArguments, "serve")
	runtimeStopped, runtimeLog := startRecoveryContainer(t, ctx, name+"-environment", runtimeArguments, strings.NewReader(""))
	waitRecoveryContainer(t, ctx, name+"-environment", runtimeStopped, runtimeLog)
	if _, err := os.Stat(selected); !os.IsNotExist(err) {
		t.Fatal("environment-only startup generated a private file", err)
	}
}

func recoveryDockerCommand(ctx context.Context, input io.Reader, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "docker", args...)
	command.Stdin = input
	return command.CombinedOutput()
}

func startRecoveryContainer(t *testing.T, ctx context.Context, name string, args []string, input io.Reader) (chan error, string) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "container.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := log.Close(); err != nil {
			t.Error(err)
		}
	})
	command := exec.CommandContext(ctx, "docker", args...)
	command.Stdin = input
	command.Stdout = log
	command.Stderr = log
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- command.Wait() }()
	t.Cleanup(func() {
		cleanupRecoveryDocker(t, "rm", "--force", name)
		select {
		case <-stopped:
		case <-time.After(10 * time.Second):
			t.Error("recovery container client did not exit")
		}
	})
	return stopped, logPath
}

func waitRecoveryContainer(t *testing.T, ctx context.Context, name string, stopped chan error, logPath string) {
	t.Helper()
	deadline := time.Now().Add(40 * time.Second)
	for {
		select {
		case err := <-stopped:
			stopped <- err
			output, readErr := os.ReadFile(logPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			t.Fatalf("server exited before readiness: %v: %s", err, strings.ReplaceAll(string(output), strings.TrimSpace(recoveryContainerPassphrase), "[redacted]"))
		default:
		}
		if _, err := recoveryDockerCommand(ctx, nil, "exec", name, "/piped", "healthcheck"); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not reach readiness in the read-only container")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func createContainerRecoveryArchive(t *testing.T, archive string) {
	t.Helper()
	source := filepath.Join(t.TempDir(), "source")
	env := filepath.Join(source, ".env")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := config.GenerateEnv(env); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("/var/lib/piped"), []byte(source))
	if err := os.WriteFile(env, data, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(context.Background(), filepath.Join(source, "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, initErr := auth.New(db).InitAdmin(context.Background(), "recovered-admin", "container fixture account password")
	closeErr := db.Close()
	if initErr != nil || closeErr != nil {
		t.Fatal(initErr, closeErr)
	}
	if err := runRecovery(cliOptions{command: "export", envFile: env, recoveryFile: archive, passphraseStdin: true}, strings.NewReader(recoveryContainerPassphrase), io.Discard); err != nil {
		t.Fatal(err)
	}
}

func cleanupRecoveryDocker(t *testing.T, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	output, err := recoveryDockerCommand(ctx, nil, args...)
	if err != nil && !bytes.Contains(output, []byte("No such container")) && !bytes.Contains(output, []byte("No such image")) {
		t.Errorf("clean up isolated recovery fixture: %v: %s", err, output)
	}
}
