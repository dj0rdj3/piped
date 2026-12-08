package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"piped/internal/auth"
	"piped/internal/config"
	"piped/internal/store"
)

func TestRestoreDatabasePromptsForANewHiddenDSN(t *testing.T) {
	for _, driver := range []string{"postgres", "mariadb", "mysql"} {
		prompts := &scriptedPrompter{lines: []string{driver, "new-destination-secret-dsn"}}
		target, err := selectRestoreDatabase(prompts)
		if err != nil || target.Driver != driver || target.DSN != "new-destination-secret-dsn" {
			t.Fatal("destination selection failed", err)
		}
		if !reflect.DeepEqual(prompts.secret, []bool{false, true}) {
			t.Fatal("DSN was not requested with echo disabled", prompts.secret)
		}
	}
	for _, driver := range []string{"", "sqlite"} {
		target, err := selectRestoreDatabase(&scriptedPrompter{lines: []string{driver}})
		if err != nil || target.Driver != "sqlite" || target.DSN != "" {
			t.Fatal("SQLite default changed", err)
		}
	}
	for _, lines := range [][]string{nil, {"unsupported"}, {"postgres"}, {"postgres", ""}} {
		if _, err := selectRestoreDatabase(&scriptedPrompter{lines: lines}); err == nil {
			t.Fatal("invalid or incomplete database selection accepted")
		}
	}
	for _, confirm := range []bool{false, true} {
		lines := []string{"separate archive passphrase"}
		expected := []bool{true}
		if confirm {
			lines = append(lines, lines[0])
			expected = append(expected, true)
		}
		prompts := &scriptedPrompter{lines: lines}
		password, err := readRecoveryPassphrase(prompts, confirm)
		if err != nil || string(password) != "separate archive passphrase" || !reflect.DeepEqual(prompts.secret, expected) {
			t.Fatal("recovery passphrase was exposed or changed", err)
		}
	}
	for _, lines := range [][]string{nil, {"first"}, {"first", "different"}} {
		if _, err := readRecoveryPassphrase(&scriptedPrompter{lines: lines}, true); err == nil {
			t.Fatal("unconfirmed recovery passphrase accepted")
		}
	}
}

func TestCLIEncryptedExportRestoreAndBareStartup(t *testing.T) {
	ctx := context.Background()
	source := filepath.Join(t.TempDir(), "source")
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(source, ".env")
	if err := config.GenerateEnv(envFile); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("/var/lib/piped"), []byte(source))
	if err := os.WriteFile(envFile, data, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, filepath.Join(source, "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.New(db).InitAdmin(ctx, "admin", "recovered account password"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_ENV_FILE", envFile)
	var output bytes.Buffer
	if err := run([]string{"database-version"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	var version store.DatabaseVersion
	if err := json.Unmarshal(output.Bytes(), &version); err != nil || version.Driver != "sqlite" || version.Pending != 0 {
		t.Fatal("database status invalid", err)
	}
	archive := filepath.Join(t.TempDir(), "installation.piped-backup")
	password := "separate archive passphrase\n"
	output.Reset()
	if err := run([]string{"export", "--passphrase-stdin", archive}, strings.NewReader(password), &output); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), strings.TrimSpace(password)) {
		t.Fatal("export printed passphrase")
	}
	targetConfig := filepath.Join(t.TempDir(), "target.env")
	if err := os.WriteFile(targetConfig, []byte("PIPED_DATABASE_DRIVER=sqlite\n"), 0600); err != nil {
		t.Fatal(err)
	}
	targetEnv := filepath.Join(t.TempDir(), "restored", ".env")
	t.Setenv("PIPED_ENV_FILE", targetEnv)
	if err := run([]string{"restore", "--target-config", targetConfig, "--passphrase-stdin", archive}, strings.NewReader(password), &output); err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadConfiguration(targetEnv)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := store.Open(ctx, settings.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.New(restored).Login(ctx, "admin", "recovered account password"); err != nil {
		t.Fatal("restored credentials unusable", err)
	}
	if err := restored.Close(); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"restore", "--target-config", targetConfig, "--passphrase-stdin", archive}, strings.NewReader(password), &output); err == nil {
		t.Fatal("initialized installation overwritten")
	}
	bareEnv := filepath.Join(t.TempDir(), "bare", ".env")
	t.Setenv("PIPED_ENV_FILE", bareEnv)
	startup := defaultStartup()
	reached := false
	stop := errors.New("restored startup reached")
	startup.database = func(_ context.Context, configuration store.Config) (*store.Store, error) {
		reached = true
		if configuration.Driver != "sqlite" || configuration.Path != filepath.Join(filepath.Dir(bareEnv), "piped.db") {
			t.Error("bare startup did not use restored configuration")
		}
		return nil, stop
	}
	if err := runWithStartup([]string{"--restore", archive, "--target-config", targetConfig, "--passphrase-stdin"}, strings.NewReader(password), &output, startup); !errors.Is(err, stop) || !reached {
		t.Fatal("bare restore did not continue startup", err)
	}

	conflictingEnv := filepath.Join(t.TempDir(), "conflicting-bare", ".env")
	t.Setenv("PIPED_ENV_FILE", conflictingEnv)
	t.Setenv("PIPED_DATABASE_DRIVER", "postgres")
	t.Setenv("PIPED_DATABASE_DSN", "must-not-connect-to-a-source-database")
	reached = false
	if err := runWithStartup([]string{"--restore", archive, "--target-config", targetConfig, "--passphrase-stdin"}, strings.NewReader(password), &output, startup); err == nil || reached || strings.Contains(err.Error(), "must-not-connect-to-a-source-database") {
		t.Fatal("bare restore opened an ambient database or disclosed its DSN", reached, err)
	}
	if _, err := config.LoadFileConfiguration(conflictingEnv); err != nil {
		t.Fatal("completed restore was lost when runtime overrides conflicted", err)
	}
}

func TestRecoveryCLIRejectsSecretArgumentsAndKeepsSupervisorArgumentsSafe(t *testing.T) {
	for _, args := range [][]string{{"export"}, {"restore"}, {"restore", "one", "two"}, {"--passphrase-stdin"}, {"--target-config", "private.env"}, {"export", "--dsn", "secret", "archive"}} {
		if _, err := parseOptions(args, io.Discard); err == nil {
			t.Fatal("invalid recovery arguments accepted", args)
		}
	}
	for _, arguments := range [][]string{{"serve", "--restore", "archive", "--target-config", "private-settings", "--passphrase-stdin"}, {"serve", "--restore=archive", "--target-config=private-settings", "--passphrase-stdin=true"}, {"serve", "-restore=archive", "-target-config=private-settings", "-passphrase-stdin=true"}} {
		if result := withoutRecoveryArguments(arguments); !reflect.DeepEqual(result, []string{"serve"}) {
			t.Fatal("supervisor would repeat restore", result)
		}
	}
	for _, command := range []string{"export", "restore", "database-version"} {
		if _, err := parseOptions([]string{command, "--help"}, io.Discard); !errors.Is(err, flag.ErrHelp) {
			t.Fatal("recovery help unavailable", command, err)
		}
	}
	if _, err := recoveryPassphrase(context.Background(), cliOptions{passphraseStdin: true}, strings.NewReader(strings.Repeat("x", 1025)), io.Discard); err == nil {
		t.Fatal("oversized passphrase accepted")
	}
	if _, err := recoveryPassphrase(context.Background(), cliOptions{}, strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("nonterminal secret prompt accepted")
	}
	if _, err := restoreDatabase(context.Background(), cliOptions{}, strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("nonterminal DSN prompt accepted")
	}
}

func TestUnattendedRestoreRequiresAnExistingPrivateDestinationConfiguration(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	missing := filepath.Join(directory, "missing.env")
	if _, err := restoreDatabase(ctx, cliOptions{restoreTargetConfig: missing}, strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("missing target configuration silently selected SQLite")
	}
	for _, contents := range []string{"PIPED_DATABASE_DRIVER=postgres\n", "PIPED_DATABASE_DRIVER=unsupported\n"} {
		if err := os.WriteFile(missing, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := restoreDatabase(ctx, cliOptions{restoreTargetConfig: missing}, strings.NewReader(""), io.Discard); err == nil {
			t.Fatal("invalid destination configuration accepted")
		}
	}
	if err := os.WriteFile(missing, []byte("PIPED_DATABASE_DRIVER=sqlite\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(missing, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := restoreDatabase(ctx, cliOptions{restoreTargetConfig: missing}, strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("public destination configuration accepted")
	}
}

func TestExplicitRestoreTargetFileIgnoresSourceEnvironment(t *testing.T) {
	t.Setenv("PIPED_DATABASE_DRIVER", "postgres")
	t.Setenv("PIPED_DATABASE_DSN", "source-process-must-not-be-used")
	path := filepath.Join(t.TempDir(), "target.env")
	if err := os.WriteFile(path, []byte("PIPED_DATABASE_DRIVER=mysql\nPIPED_DATABASE_DSN=new-explicit-target\n"), 0600); err != nil {
		t.Fatal(err)
	}
	target, err := restoreDatabase(context.Background(), cliOptions{restoreTargetConfig: path}, strings.NewReader(""), io.Discard)
	if err != nil || target.Driver != "mysql" || target.DSN != "new-explicit-target" {
		t.Fatal("source environment replaced explicit restore target", err)
	}
}
