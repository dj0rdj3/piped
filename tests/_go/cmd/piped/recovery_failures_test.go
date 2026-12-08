package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/recovery"
	"piped/internal/store"
)

var errRecoveryInput = errors.New("recovery input failed")

type recoveryInputFailure struct{}

func (recoveryInputFailure) Read([]byte) (int, error) { return 0, errRecoveryInput }

func recoveryConfigurationFixture(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	filename := filepath.Join(directory, ".env")
	configuration := "PIPED_DATA_DIRECTORY=" + directory + "\nPIPED_ENCRYPTION_KEY=" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{42}, 32)) + "\n"
	if err := os.WriteFile(filename, []byte(configuration), 0600); err != nil {
		t.Fatal(err)
	}
	return filename
}

func TestRecoveryCLICannotHideInputConfigurationOrValidationFailures(t *testing.T) {
	env := recoveryConfigurationFixture(t)
	missing := filepath.Join(t.TempDir(), "missing")
	target := filepath.Join(t.TempDir(), "destination.env")
	if err := os.WriteFile(target, []byte("PIPED_DATABASE_DRIVER=sqlite\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, options := range []cliOptions{
		{command: "database-version", envFile: missing},
		{command: "database-version", envFile: env},
		{command: "export", envFile: missing, recoveryFile: filepath.Join(t.TempDir(), "backup"), passphraseStdin: true},
		{command: "restore", envFile: env, recoveryFile: missing, passphraseStdin: true, restoreTargetConfig: missing},
		{command: "restore", envFile: env, recoveryFile: missing, passphraseStdin: true, restoreTargetConfig: target},
	} {
		var output bytes.Buffer
		if err := runRecovery(options, strings.NewReader("separate recovery passphrase"), &output); err == nil || output.Len() != 0 {
			t.Fatal("failed recovery operation claimed success", options.command, err, output.String())
		}
	}
	if err := runRecovery(cliOptions{command: "export", passphraseStdin: true}, recoveryInputFailure{}, io.Discard); !errors.Is(err, errRecoveryInput) {
		t.Fatal("recovery input failure was hidden", err)
	}
}

func TestServerCannotStartWithAnUnreconciledRestoreJournal(t *testing.T) {
	env := recoveryConfigurationFixture(t)
	journal := filepath.Join(filepath.Dir(env), ".piped-restore-pending")
	if err := os.WriteFile(journal, []byte("invalid restore intent"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_ENV_FILE", env)
	startup := defaultStartup()
	reached := false
	startup.database = func(context.Context, store.Config) (*store.Store, error) {
		reached = true
		return nil, errors.New("database startup must not run")
	}
	if err := runWithStartup(nil, strings.NewReader(""), io.Discard, startup); !errors.Is(err, recovery.ErrArchive) || reached {
		t.Fatal("startup bypassed an invalid recovery journal", reached, err)
	}
	data, err := os.ReadFile(journal)
	if err != nil || string(data) != "invalid restore intent" {
		t.Fatal("failed startup removed recovery evidence", err)
	}
}
