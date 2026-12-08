package main

import (
	"context"
	"io"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRecoveryTerminalHidesPassphraseAndNewDestinationDSN(t *testing.T) {
	for _, scenario := range []string{"export-passphrase", "restore-passphrase", "destination"} {
		t.Run(scenario, func(t *testing.T) {
			master, slave := terminalPair(t)
			reader, writer := io.Pipe()
			defer reader.Close()
			defer writer.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			done := make(chan error, 1)
			secret := "a separate hidden recovery secret"
			go func() {
				if scenario == "destination" {
					target, err := restoreDatabase(ctx, cliOptions{}, slave, writer)
					if err == nil && (target.Driver != "postgres" || target.DSN != secret) {
						t.Error("terminal did not return the newly entered destination")
					}
					done <- err
					return
				}
				command := "restore"
				if scenario == "export-passphrase" {
					command = "export"
				}
				passphrase, err := recoveryPassphrase(ctx, cliOptions{command: command}, slave, writer)
				if err == nil && string(passphrase) != secret {
					t.Error("terminal changed the passphrase")
				}
				clear(passphrase)
				done <- err
			}()
			prompt := func(expected, reply string, hidden bool) {
				t.Helper()
				data := make([]byte, len(expected))
				if _, err := io.ReadFull(reader, data); err != nil || string(data) != expected {
					t.Fatal("unexpected recovery prompt", string(data), err)
				}
				mode, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
				if err != nil {
					t.Fatal(err)
				}
				if hidden && mode.Lflag&(unix.ECHO|unix.ECHONL) != 0 {
					t.Fatal("recovery secret is echoed")
				}
				if _, err := io.WriteString(master, reply+"\n"); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "destination" {
				prompt("Destination database (sqlite/postgres/mariadb/mysql) [sqlite]: ", "postgres", false)
				prompt("New destination DSN (empty Piped database, input hidden): ", secret, true)
			} else {
				prompt("Recovery passphrase: ", secret, true)
				if scenario == "export-passphrase" {
					prompt("\nConfirm recovery passphrase: ", secret, true)
				}
			}
			// Hidden reads emit one newline, never the entered value.
			newline := make([]byte, 1)
			if _, err := io.ReadFull(reader, newline); err != nil || string(newline) != "\n" {
				t.Fatal("unexpected recovery terminal output", err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("recovery terminal did not finish")
			}
			mode, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
			if err != nil || mode.Lflag&unix.ECHO == 0 {
				t.Fatal("recovery terminal did not restore echo", err)
			}
		})
	}
}
