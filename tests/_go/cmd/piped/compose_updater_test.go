package main

import (
	"io"
	"strings"
	"testing"
)

func TestComposeUpdaterOptionsRemainOperatorOnly(t *testing.T) {
	options, err := parseOptions([]string{"updater", "--compose-directory", "/srv/piped-compose", "--state-directory", "/srv/piped-compose/.piped-updater-state", "--container", "piped"}, io.Discard)
	if err != nil || options.composeDirectory != "/srv/piped-compose" || options.updateStateDirectory != "/srv/piped-compose/.piped-updater-state" || options.updateContainer != "piped" {
		t.Fatal("Compose updater options were lost", options, err)
	}
	if _, err := parseOptions([]string{"--compose-directory", "/srv/piped-compose"}, io.Discard); err == nil {
		t.Fatal("application process accepted operator-only Compose configuration")
	}
	if _, err := parseOptions([]string{"updater", "--compose-directory"}, io.Discard); err == nil {
		t.Fatal("missing project argument was accepted")
	}
	err = run([]string{"updater", "--compose-directory", "relative/project"}, strings.NewReader(""), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatal("unsafe project path reached engine startup", err)
	}
}

func TestCompanionUpdaterArgumentsAreRestrictedToOperatorMode(t *testing.T) {
	options, err := parseOptions([]string{"updater", "--updater-container", "piped-updater", "--handoff", strings.Repeat("a", 32)}, io.Discard)
	if err != nil || options.updaterCompanion != "piped-updater" || options.updaterHandoff != strings.Repeat("a", 32) {
		t.Fatal("companion handoff options were lost", options, err)
	}
	for _, flag := range []string{"--updater-container", "--handoff"} {
		if _, err := parseOptions([]string{flag, "operator-only"}, io.Discard); err == nil {
			t.Fatal("application process accepted updater control", flag)
		}
	}
}
