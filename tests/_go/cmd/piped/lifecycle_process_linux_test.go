package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"piped/internal/access"
	"strings"
	"syscall"
	"testing"
	"time"

	"piped/internal/config"
	"piped/internal/hosts"
	"piped/internal/jobs"
	"piped/internal/recovery"
	"piped/internal/secrets"
	"piped/internal/store"
	"piped/internal/update"
)

type startupFixture struct {
	directory string
	database  string
	address   string
	actor     store.Actor
	vault     *secrets.Vault
	job       store.Job
}

func pendingStartupFixture(t *testing.T, address string) startupFixture {
	t.Helper()
	directory := t.TempDir()
	path := filepath.Join(directory, ".env")
	if err := config.GenerateEnv(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.NewReplacer("127.0.0.1:8080", address, "PIPED_DATA_DIRECTORY=/var/lib/piped", "PIPED_DATA_DIRECTORY="+filepath.Join(directory, "data"), "PIPED_PLUGIN_DIRECTORY=/var/lib/piped/plugins", "PIPED_PLUGIN_DIRECTORY=", "PIPED_PLUGIN_DATA_DIRECTORY=/var/lib/piped/plugin-data", "PIPED_PLUGIN_DATA_DIRECTORY=").Replace(string(data))), 0600); err != nil {
		t.Fatal(err)
	}
	configuration, err := config.LoadConfiguration(path)
	if err != nil {
		t.Fatal(err)
	}
	fixture := startupFixture{directory: directory, database: filepath.Join(directory, "data", "piped.db"), address: address, vault: configuration.Vault}
	db, err := store.Open(context.Background(), fixture.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	user, err := db.InitAdmin(ctx, "admin", "fixture-hash")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSession(ctx, user, "fixture-session", time.Now().Unix(), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	fixture.actor = access.Authenticated(user, access.SessionIdentity{Hash: "fixture-session"})
	hostService, err := hosts.New(ctx, db, fixture.vault)
	if err != nil {
		t.Fatal(err)
	}
	password := "fixture-password"
	host, err := hostService.Save(ctx, fixture.actor, "", hosts.Input{Name: "Fixture", Address: "127.0.0.1", Port: 1, Username: "fixture", Password: &password})
	if err != nil {
		t.Fatal(err)
	}
	jobService, err := jobs.New(ctx, db, fixture.vault)
	if err != nil {
		t.Fatal(err)
	}
	fixture.job, err = jobService.Save(ctx, fixture.actor, "", jobs.Input{Name: "Fixture", Script: "echo should-not-replay", HostIDs: []string{host.ID}, ExecutionMode: "sequential"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AdmitRun(ctx, fixture.actor, store.RunAdmission{ID: "unfinished", RequestID: "unfinished-fixture", JobID: fixture.job.ID, Version: fixture.job.Version}); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func TestStartupFailuresDoNotRecoverUnfinishedRuns(t *testing.T) {
	for _, kind := range []string{"occupied listener", "wrong vault"} {
		t.Run(kind, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			fixture := pendingStartupFixture(t, listener.Addr().String())
			path := filepath.Join(fixture.directory, ".env")
			if kind == "wrong vault" {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				_, settings, _ := strings.Cut(string(data), "\n")
				wrong := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{83}, 32))
				if err := os.WriteFile(path, []byte("PIPED_ENCRYPTION_KEY="+wrong+"\n"+settings), 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(fixture.directory)
			t.Setenv("PIPED_ENV_FILE", path)
			var output bytes.Buffer
			if err := run(nil, strings.NewReader(""), &output); err == nil {
				t.Fatal("startup unexpectedly succeeded")
			}
			if strings.Contains(output.String(), "Piped listening") {
				t.Fatal("failed startup announced readiness")
			}
			db, err := store.Open(context.Background(), fixture.database)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			run, err := db.Run(context.Background(), fixture.actor, "unfinished")
			if err != nil || run.Status != "running" || run.FinishedAt != 0 || len(run.Hosts) != 1 || run.Hosts[0].FinishedAt != 0 {
				t.Fatalf("failed startup modified unfinished work: %+v, %v", run, err)
			}
		})
	}
}

func TestStartupProcessHelper(t *testing.T) {
	if os.Getenv("PIPED_TEST_STARTUP_PROCESS") != "1" {
		return
	}
	if version := os.Getenv("PIPED_TEST_STARTUP_VERSION"); version != "" {
		update.Version = version
	}
	os.Args = []string{"piped"}
	main()
}

func TestPendingUpgradeStartupStopsWhenItsGateFailsOrShutdownBegins(t *testing.T) {
	for _, scenario := range []string{"damaged state", "shutdown"} {
		t.Run(scenario, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := listener.Addr().String()
			listener.Close()
			fixture := pendingStartupFixture(t, address)
			envFile := filepath.Join(fixture.directory, ".env")
			schema, err := store.SchemaFingerprint()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := recovery.PrepareUpgrade(ctx, envFile, "v1.0.0-beta7", "v1.0.0", schema); err != nil {
				t.Fatal(err)
			}
			stateFile := filepath.Join(fixture.directory, "data", ".piped-upgrade", "current")
			original, err := os.ReadFile(stateFile)
			if err != nil {
				t.Fatal(err)
			}
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartupProcessHelper$")
			if testing.CoverMode() != "" && os.Getenv("GOCOVERDIR") != "" {
				command.Args = append(command.Args, "-test.gocoverdir="+os.Getenv("GOCOVERDIR"))
			}
			command.Env = append(os.Environ(), "PIPED_TEST_STARTUP_PROCESS=1", "PIPED_TEST_STARTUP_VERSION=v1.0.0", "PIPED_UPDATE_CHILD=1", "PIPED_ENV_FILE="+envFile)
			command.Dir = fixture.directory
			var logs bytes.Buffer
			command.Stdout, command.Stderr = &logs, &logs
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			var processErr error
			go func() {
				defer close(done)
				processErr = command.Wait()
			}()
			defer func() {
				command.Process.Kill()
				<-done
			}()
			client := &http.Client{Timeout: 200 * time.Millisecond}
			deadline := time.Now().Add(8 * time.Second)
			for {
				response, err := client.Get("http://" + address + "/api/health")
				if err == nil {
					io.Copy(io.Discard, response.Body)
					response.Body.Close()
					if response.StatusCode == http.StatusOK {
						break
					}
				}
				select {
				case <-done:
					t.Fatal("candidate exited before reaching its closed commit gate", processErr, logs.String())
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("candidate did not reach its closed commit gate")
				}
				time.Sleep(10 * time.Millisecond)
			}
			response, err := client.Get("http://" + address + "/api/ready")
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, response.Body)
			response.Body.Close()
			client.CloseIdleConnections()
			if response.StatusCode != http.StatusServiceUnavailable {
				t.Fatal("uncommitted candidate reported public readiness", response.StatusCode)
			}
			if scenario == "damaged state" {
				if err := os.WriteFile(stateFile, []byte("damaged private state"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := command.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				command.Process.Kill()
				<-done
				t.Fatal("candidate exceeded its graceful shutdown budget", logs.String())
			}
			if processErr != nil || strings.Contains(logs.String(), "update commit gate failed") != (scenario == "damaged state") {
				t.Fatal("candidate failed to distinguish a gate error from ordinary shutdown", processErr, logs.String())
			}
			if err := os.WriteFile(stateFile, original, 0600); err != nil {
				t.Fatal(err)
			}
			if err := recovery.RollbackUpgrade(ctx, envFile); err != nil {
				t.Fatal("failed candidate prevented exact source restoration", err)
			}
			if err := recovery.CommitUpgrade(ctx, envFile, "v1.0.0-beta7"); err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(ctx, fixture.database)
			if err != nil {
				t.Fatal("failed candidate retained database ownership", err)
			}
			defer db.Close()
			originalRun, err := db.Run(ctx, fixture.actor, "unfinished")
			if err != nil || originalRun.Status != "running" || originalRun.FinishedAt != 0 {
				t.Fatal("rollback lost original unfinished history", originalRun.Status, err)
			}
		})
	}
}

func TestServerSignalsRecoverWithoutReplayAndReleaseDatabase(t *testing.T) {
	for _, signal := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT} {
		t.Run(signal.String(), func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := listener.Addr().String()
			listener.Close()
			fixture := pendingStartupFixture(t, address)
			path := filepath.Join(fixture.directory, ".env")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			command := exec.Command(os.Args[0], "-test.run=^TestStartupProcessHelper$")
			if testing.CoverMode() != "" && os.Getenv("GOCOVERDIR") != "" {
				command.Args = append(command.Args, "-test.gocoverdir="+os.Getenv("GOCOVERDIR"))
			}
			command.Env = append(os.Environ(), "PIPED_TEST_STARTUP_PROCESS=1", "PIPED_ENV_FILE="+path)
			command.Dir = fixture.directory
			command.Stdout, command.Stderr = io.Discard, io.Discard
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			var processErr error
			go func() {
				defer close(done)
				processErr = command.Wait()
			}()
			defer func() {
				command.Process.Kill()
				<-done
			}()
			client := &http.Client{Timeout: 200 * time.Millisecond}
			deadline := time.Now().Add(10 * time.Second)
			for {
				select {
				case <-done:
					t.Fatalf("startup process exited: %v", processErr)
				default:
				}
				response, err := client.Get("http://" + address + "/api/health")
				if err == nil {
					response.Body.Close()
					if response.StatusCode == 200 {
						break
					}
				}
				if time.Now().After(deadline) {
					t.Fatal("startup did not become ready")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := command.Process.Signal(signal); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				t.Fatal("signal shutdown did not finish")
			}
			if processErr != nil {
				t.Fatalf("signal shutdown failed: %v", processErr)
			}
			connection, err := net.DialTimeout("tcp", address, time.Second)
			if err == nil {
				connection.Close()
				t.Fatal("shutdown left a listener open")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("startup/shutdown changed deployment configuration")
			}
			db, err := store.Open(context.Background(), fixture.database)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.VerifyVault(context.Background(), fixture.vault); err != nil {
				t.Fatal(err)
			}
			runs, err := db.Runs(context.Background(), fixture.actor, fixture.job.ID)
			if err != nil || len(runs) != 1 || runs[0].Status != "failed" || runs[0].FinishedAt == 0 {
				t.Fatalf("recovery replayed or failed to finish the old run: %+v, %v", runs, err)
			}
		})
	}
}
