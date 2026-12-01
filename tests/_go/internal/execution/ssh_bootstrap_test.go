package execution

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"piped/internal/secrets"
)

type bootstrapSessionFixture struct {
	calls int
	err   error
}

func (s *bootstrapSessionFixture) Start(command string) error {
	s.calls++
	if command != "fixture-bootstrap" {
		return errors.New("unexpected bootstrap command")
	}
	return s.err
}

type bootstrapWriterFixture struct {
	frames   [][]byte
	borrowed [][]byte
	err      error
	short    bool
}

func (w *bootstrapWriterFixture) Write(data []byte) (int, error) {
	w.frames = append(w.frames, bytes.Clone(data))
	w.borrowed = append(w.borrowed, data)
	if w.err != nil {
		return 0, w.err
	}
	if w.short {
		return len(data) - 1, nil
	}
	return len(data), nil
}
func readyBootstrap() <-chan struct{} { ready := make(chan struct{}); close(ready); return ready }

func TestSSHBootstrapPreservesBinaryFramesAndErasesTemporarySecrets(t *testing.T) {
	session := &bootstrapSessionFixture{}
	writer := &bootstrapWriterFixture{}
	value := []byte(strings.Repeat("secret-", 300) + "\u00e9")
	bootstrap := sshBootstrap{session: session, input: writer, command: "fixture-bootstrap", password: []byte("sudo-secret"), environment: []secrets.Variable{{Name: "TOKEN", Value: value}}, ready: readyBootstrap(), started: readyBootstrap()}
	if err := bootstrap.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if session.calls != 1 || len(writer.frames) != 2 || string(writer.frames[0]) != "sudo-secret\n" {
		t.Fatal("bootstrap changed command or password framing")
	}
	scanner := bufio.NewScanner(bytes.NewReader(writer.frames[1]))
	if !scanner.Scan() || scanner.Text() != "TOKEN" {
		t.Fatal("environment name changed")
	}
	if !scanner.Scan() {
		t.Fatal("missing frame count")
	}
	count, err := strconv.Atoi(scanner.Text())
	if err != nil || count < 2 {
		t.Fatal("long secret was not chunked", err)
	}
	var encoded strings.Builder
	for range count {
		if !scanner.Scan() || len(scanner.Bytes()) > 1024 {
			t.Fatal("invalid bounded secret chunk")
		}
		encoded.WriteString(scanner.Text())
	}
	if scanner.Scan() || scanner.Err() != nil {
		t.Fatal("unexpected trailing environment frames", scanner.Err())
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded.String())
	if err != nil || !bytes.Equal(decoded, value) {
		t.Fatal("environment framing changed secret bytes", err)
	}
	for _, frame := range writer.borrowed {
		for _, b := range frame {
			if b != 0 {
				t.Fatal("temporary plaintext frame retained after bootstrap")
			}
		}
	}
	if string(bootstrap.password) != "sudo-secret" || !bytes.Equal(value, bootstrap.environment[0].Value) {
		t.Fatal("bootstrap modified caller-owned secrets")
	}
}

func TestSSHBootstrapRejectsFailedAndShortSecretWritesWithoutRetry(t *testing.T) {
	for _, kind := range []string{"sudo", "environment"} {
		for _, short := range []bool{false, true} {
			t.Run(kind+"/short="+strconv.FormatBool(short), func(t *testing.T) {
				session := &bootstrapSessionFixture{}
				writer := &bootstrapWriterFixture{short: short}
				want := error(io.ErrShortWrite)
				if !short {
					writer.err = io.ErrClosedPipe
					want = io.ErrClosedPipe
				}
				bootstrap := sshBootstrap{session: session, input: writer, command: "fixture-bootstrap", ready: readyBootstrap(), started: readyBootstrap()}
				if kind == "sudo" {
					bootstrap.password = []byte("private password")
				} else {
					bootstrap.environment = []secrets.Variable{{Name: "TOKEN", Value: []byte("private value")}}
				}
				if err := bootstrap.start(context.Background()); !errors.Is(err, want) {
					t.Fatal("incomplete secret transfer reported successful bootstrap", err)
				}
				if session.calls != 1 || len(writer.frames) != 1 {
					t.Fatal("failed secret transfer retried or skipped command", session.calls, len(writer.frames))
				}
				for _, frame := range writer.borrowed {
					for _, b := range frame {
						if b != 0 {
							t.Fatal("failed transfer retained plaintext")
						}
					}
				}
			})
		}
	}
}

func TestSSHBootstrapDoesNotWriteAfterCancellationOrCommandRefusal(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		session := &bootstrapSessionFixture{err: io.ErrClosedPipe}
		writer := &bootstrapWriterFixture{}
		ctx, cancel := context.WithCancel(context.Background())
		if cancelled {
			cancel()
		}
		defer cancel()
		bootstrap := sshBootstrap{session: session, input: writer, command: "fixture-bootstrap", password: []byte("private password")}
		if err := bootstrap.start(ctx); err == nil || len(writer.frames) != 0 {
			t.Fatal("failed command wrote secret", err)
		}
		if cancelled && session.calls != 0 {
			t.Fatal("cancelled bootstrap sent command")
		}
	}
}
