package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"piped/internal/auth"
	"piped/internal/store"
)

func terminalPair(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { slave.Close() })
	return master, slave
}

func TestHiddenTerminalInputAndRestoration(t *testing.T) {
	for _, action := range []string{"success", "cancel", "eof", "too-long"} {
		t.Run(action, func(t *testing.T) {
			master, slave := terminalPair(t)
			before, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			readOutput, writeOutput, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer readOutput.Close()
			defer writeOutput.Close()
			prompts, err := newTerminalPrompter(ctx, slave, writeOutput)
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				value string
				err   error
			}
			done := make(chan result, 1)
			go func() { value, err := prompts.ReadLine("Password: ", true); done <- result{value, err} }()
			prompt := make([]byte, len("Password: "))
			if _, err := io.ReadFull(readOutput, prompt); err != nil {
				t.Fatal(err)
			}
			hidden, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}
			if hidden.Lflag&(unix.ECHO|unix.ECHONL) != 0 {
				t.Fatal("password input is echoed")
			}
			password := "  a private password with spaces  "
			switch action {
			case "success":
				_, err = io.WriteString(master, password+"\n")
			case "cancel":
				cancel()
			case "eof":
				_, err = master.Write([]byte{4})
			case "too-long":
				_, err = io.WriteString(master, strings.Repeat("x", 1025)+"\n")
			}
			if err != nil {
				t.Fatal(err)
			}
			var got result
			select {
			case got = <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("terminal read did not finish")
			}
			switch action {
			case "success":
				if got.err != nil || got.value != password {
					t.Fatalf("password read failed: %v", got.err)
				}
			case "cancel":
				if !errors.Is(got.err, context.Canceled) {
					t.Fatalf("cancel: %v", got.err)
				}
			case "eof":
				if !errors.Is(got.err, io.EOF) {
					t.Fatalf("EOF: %v", got.err)
				}
			case "too-long":
				if got.err == nil {
					t.Fatal("oversized input accepted")
				}
			}
			after, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}
			if *before != *after {
				t.Fatal("terminal settings were not restored")
			}
		})
	}
}

func TestRegisterRequiresTerminal(t *testing.T) {
	if _, err := newTerminalPrompter(context.Background(), strings.NewReader("secret"), &bytes.Buffer{}); err == nil {
		t.Fatal("accepted piped input")
	}
	f, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := newTerminalPrompter(context.Background(), f, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted regular file input")
	}
}

func TestIdlePasswordPromptWaitsForCancellationAndRestoresEcho(t *testing.T) {
	_, slave := terminalPair(t)
	original, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()
	var output bytes.Buffer
	prompt, err := newTerminalPrompter(ctx, slave, &output)
	if err != nil {
		t.Fatal(err)
	}
	value, err := prompt.ReadLine("Password: ", true)
	if !errors.Is(err, context.DeadlineExceeded) || value != "" {
		t.Fatal("idle password input ended before caller cancellation", value, err)
	}
	restored, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil || *restored != *original {
		t.Fatal("idle password cancellation did not restore terminal settings", restored, err)
	}
	if output.String() != "Password: \n" {
		t.Fatal("idle password prompt emitted unexpected content", output.String())
	}
}

type terminalOutputFailure struct{ close func() }

func (w terminalOutputFailure) Write([]byte) (int, error) {
	if w.close != nil {
		w.close()
	}
	return 0, io.ErrClosedPipe
}

func TestTerminalFailuresDoNotReturnPasswordAndPreserveRestorationErrors(t *testing.T) {
	t.Run("closed input", func(t *testing.T) {
		_, slave := terminalPair(t)
		slave.Close()
		p := &terminalPrompter{ctx: context.Background(), file: slave, output: io.Discard}
		if value, err := p.ReadLine("Password: ", true); err == nil || value != "" {
			t.Fatal("closed terminal returned a password", err)
		}
	})
	t.Run("failed prompt", func(t *testing.T) {
		_, slave := terminalPair(t)
		p := &terminalPrompter{ctx: context.Background(), file: slave, output: terminalOutputFailure{}}
		if value, err := p.ReadLine("Password: ", true); !errors.Is(err, io.ErrClosedPipe) || value != "" {
			t.Fatal("failed prompt returned a password", err)
		}
	})
	t.Run("failed restoration", func(t *testing.T) {
		_, slave := terminalPair(t)
		p := &terminalPrompter{ctx: context.Background(), file: slave, output: terminalOutputFailure{close: func() { slave.Close() }}}
		if value, err := p.ReadLine("Password: ", true); !errors.Is(err, io.ErrClosedPipe) || !strings.Contains(err.Error(), "restore terminal settings") || value != "" {
			t.Fatal("restoration failure was lost", err)
		}
	})
}

func TestRegisterCommandUsesInteractiveTerminalAndConfiguredDatabase(t *testing.T) {
	directory := t.TempDir()
	t.Chdir(directory)
	t.Setenv("PIPED_ENV_FILE", ".env")
	if err := os.WriteFile(".env", []byte("PIPED_DATABASE_PATH=data/registered.db\n"), 0600); err != nil {
		t.Fatal(err)
	}
	master, slave := terminalPair(t)
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	done := make(chan error, 1)
	go func() { done <- run([]string{"register"}, slave, writer) }()
	prompt := func(expected string, reply string) {
		t.Helper()
		data := make([]byte, len(expected))
		if _, err := io.ReadFull(reader, data); err != nil || string(data) != expected {
			t.Fatal("unexpected registration prompt", string(data), err)
		}
		if _, err := io.WriteString(master, reply+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	prompt("Administrator username [admin]: ", "admin")
	prompt("Password (8-128 characters): ", "valid-fixture-password")
	prompt("\nConfirm password: ", "valid-fixture-password")
	success := make([]byte, len("\nCreated administrator: admin\n"))
	if _, err := io.ReadFull(reader, success); err != nil || string(success) != "\nCreated administrator: admin\n" {
		t.Fatal("registration did not confirm account", string(success), err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("registration did not finish")
	}
	db, err := store.Open(context.Background(), "data/registered.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := auth.New(db)
	if _, _, err := service.Login(context.Background(), "admin", "valid-fixture-password"); err != nil {
		t.Fatal("registration did not persist requested credentials", err)
	}
}
