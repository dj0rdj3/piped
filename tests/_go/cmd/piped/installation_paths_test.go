package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/config"
	"piped/internal/store"
)

func TestStartupRefusesUpdaterNamespaceCollisionsBeforeOpeningTheDatabase(t *testing.T) {
	base := t.TempDir()
	source := configurationFixture(t, "PIPED_DATA_DIRECTORY="+base+"\n")
	path := filepath.Join(base, ".piped-update-progress.json")
	if err := os.Rename(source, path); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadConfiguration(path); err != nil {
		t.Fatal("private configuration control is invalid", err)
	}
	t.Setenv("PIPED_ENV_FILE", path)
	startup := defaultStartup()
	opened := false
	startup.database = func(context.Context, store.Config) (*store.Store, error) {
		opened = true
		return nil, errors.New("database must not be opened")
	}
	err = runWithStartup(nil, strings.NewReader(""), &bytes.Buffer{}, startup)
	after, readErr := os.ReadFile(path)
	if err == nil || opened || readErr != nil || !bytes.Equal(before, after) {
		t.Fatal("unsafe installation reached startup writes or changed configuration", err, opened, readErr)
	}
}
