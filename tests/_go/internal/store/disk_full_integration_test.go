package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestDiskFullPreservesAcknowledgedOutputAndAllowsRecovery(t *testing.T) {
	if os.Getenv("PIPED_DISK_FULL_TESTS") != "1" {
		t.Skip("explicit bounded Docker tmpfs exhaustion fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	directory := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := os.OpenFile(filepath.Join(directory, "disk.test"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(target, source)
	closeErr := target.Close()
	if copyErr != nil || closeErr != nil {
		t.Fatal(copyErr, closeErr)
	}
	if err := os.WriteFile(filepath.Join(directory, "Dockerfile"), []byte("FROM piped:local\nCOPY --chmod=0555 disk.test /disk.test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	image := fmt.Sprintf("piped-disk-full-fixture:%d", os.Getpid())
	command := func(args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("owned disk-full fixture command failed: %v: %s", err, out)
		}
		return bytes.TrimSpace(out)
	}
	command("build", "--pull=false", "--network=none", "--tag", image, directory)
	t.Cleanup(func() {
		out, err := exec.Command("docker", "image", "rm", image).CombinedOutput()
		if err != nil {
			t.Errorf("remove owned fixture image: %v: %s", err, out)
		}
	})
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		uid, gid = 65532, 65532
	}
	id := string(command("create", "--read-only", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges:true", "--memory=512m", "--memory-swap=512m", "--pids-limit=64", "--user", fmt.Sprintf("%d:%d", uid, gid), "--tmpfs", fmt.Sprintf("/fixture:rw,size=16m,mode=0700,uid=%d,gid=%d", uid, gid), "--tmpfs", "/tmp:rw,size=24m,mode=1777", "--env", "PIPED_DISK_FULL_CHILD=1", "--env", "GOMEMLIMIT=384MiB", "--env", "GOMAXPROCS=2", "--entrypoint", "/disk.test", image, "-test.run=^TestDiskFullFixtureProcess$", "-test.v"))
	t.Cleanup(func() {
		out, err := exec.Command("docker", "rm", "--force", id).CombinedOutput()
		if err != nil {
			t.Errorf("remove owned fixture container: %v: %s", err, out)
		}
	})
	command("start", id)
	exit := command("wait", id)
	logs := command("logs", id)
	if string(exit) != "0" {
		t.Fatalf("disk-full recovery failed: exit=%s: %s", exit, logs)
	}
	var state struct {
		State struct {
			OOMKilled bool
			ExitCode  int
		}
	}
	if err := json.Unmarshal(command("inspect", id), new([]any)); err != nil {
		t.Fatal(err)
	}
	var infos []struct {
		State struct {
			OOMKilled bool
			ExitCode  int
		}
	}
	if err := json.Unmarshal(command("inspect", id), &infos); err != nil || len(infos) != 1 {
		t.Fatal(err)
	}
	state.State = infos[0].State
	if state.State.OOMKilled || state.State.ExitCode != 0 {
		t.Fatal("fixture terminated instead of handling disk-full", state)
	}
	t.Logf("Actual ENOSPC in isolated 16 MiB tmpfs; acknowledged output and recovery preserved: %s", logs)
}

func TestDiskFullFixtureProcess(t *testing.T) {
	if os.Getenv("PIPED_DISK_FULL_CHILD") != "1" {
		t.Skip("owned container process only")
	}
	ctx := context.Background()
	filename := "/fixture/piped.db"
	db, err := Open(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	user, err := db.InitAdmin(ctx, "fixture", "hash")
	if err != nil {
		t.Fatal(err)
	}
	actor := actorFor(t, db, user, "fixture-session")
	if _, err := db.SaveHost(ctx, actor, Host{ID: "host", Name: "Fixture", Address: "localhost", Port: 22, Username: "fixture"}, []byte("opaque-store-ciphertext"), nil, true); err != nil {
		t.Fatal(err)
	}
	job, err := db.SaveJob(ctx, actor, Job{ID: "job", Name: "Fixture", Script: "echo fixture", HostIDs: []string{"host"}, ExecutionMode: "sequential"}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AdmitRun(ctx, actor, RunAdmission{ID: "archive", RequestID: "archive", JobID: job.ID, Version: job.Version}); err != nil {
		t.Fatal(err)
	}
	owner, err := db.AcquireExecutionOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, err := owner.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	owned := owner.Context(ctx)
	reserve := "/fixture/reserve"
	if err := os.WriteFile(reserve, bytes.Repeat([]byte("r"), 2<<20), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("/fixture/filler", bytes.Repeat([]byte("f"), 8<<20), 0600); err != nil {
		t.Fatal(err)
	}
	packet := func(index int) []byte { return bytes.Repeat([]byte(fmt.Sprintf("%08d", index)), 8192) }
	var acknowledged bytes.Buffer
	failed := -1
	for index := range 256 {
		data := packet(index)
		if err := db.AppendOutput(owned, "archive", "host", data); err != nil {
			failed = index
			break
		}
		acknowledged.Write(data)
	}
	if failed < 0 || failed == 0 {
		t.Fatal("fixture did not reach disk exhaustion after durable output", failed)
	}
	if err := os.Remove(reserve); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRunHost(owned, "archive", "host", "failed", "output storage exhausted", nil); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun(owned, "archive", "failed"); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkStopped(ctx); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, filename)
	if err != nil {
		t.Fatal("reopen after ENOSPC", err)
	}
	var actual bytes.Buffer
	for _, chunk := range readAllOutput(t, db, actor) {
		actual.Write(chunk.Data)
	}
	// A failed commit may be uncertain, but is never retried. It can contain only
	// one additional complete attempted packet, never a truncated or duplicate one.
	want := acknowledged.Bytes()
	if !bytes.Equal(actual.Bytes(), want) && !bytes.Equal(actual.Bytes(), append(bytes.Clone(want), packet(failed)...)) {
		t.Fatal("acknowledged output truncated, reordered or replayed")
	}
	runs, err := db.Runs(ctx, actor, "job")
	if err != nil || len(runs) != 1 || runs[0].Status != "failed" {
		t.Fatal("failure status did not survive recovery", runs, err)
	}
	t.Logf("%d complete packets acknowledged before real disk-full; durable failed status reopened", failed)
}
