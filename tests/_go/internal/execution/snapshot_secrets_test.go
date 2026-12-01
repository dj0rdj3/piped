package execution

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"golang.org/x/crypto/ssh"
	"piped/internal/secrets"
	"piped/internal/store"
)

func TestCorruptSnapshotSecretsNeverReachTheSSHRunner(t *testing.T) {
	vault, err := secrets.New(bytes.Repeat([]byte{37}, 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		secret store.JobSecret
	}{
		{"damaged ciphertext", store.JobSecret{Name: "TOKEN", Ciphertext: []byte("damaged-ciphertext")}},
		{"wrong job binding", store.JobSecret{Name: "TOKEN", Ciphertext: vault.Seal("job:other:env:TOKEN", []byte("private-value"))}},
		{"invalid variable name", store.JobSecret{Name: "BAD NAME", Ciphertext: vault.Seal("job:job:env:BAD NAME", []byte("private-value"))}},
		{"invalid stored UTF-8", store.JobSecret{Name: "TOKEN", Ciphertext: vault.Seal("job:job:env:TOKEN", []byte{0xff})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			engine := &Engine{vault: vault, runner: func(context.Context, store.Connection, string, io.Writer, func(io.WriteCloser), func(ssh.PublicKey) error) (*int, error) {
				calls++
				return nil, nil
			}}
			host := &hostExecution{ctx: context.Background(), run: &runController{}}
			var output bytes.Buffer
			code, err := engine.runHost(host, store.Connection{JobID: "job", JobSecrets: []store.JobSecret{tc.secret}}, "echo fixture", &output, func() {}, func(ssh.PublicKey) error { return nil })
			if err == nil || code != nil || calls != 0 || output.Len() != 0 {
				t.Fatalf("corrupt snapshot reached a runner or emitted output: code=%v calls=%d err=%v", code, calls, err)
			}
			if bytes.Contains([]byte(err.Error()), []byte("private-value")) {
				t.Fatal("snapshot failure disclosed a secret")
			}
		})
	}
}

func TestAdmittedSecretsAreMaskedAndClearedAfterRemoteCompletion(t *testing.T) {
	vault, err := secrets.New(bytes.Repeat([]byte{38}, 32))
	if err != nil {
		t.Fatal(err)
	}
	var plaintext []byte
	engine := &Engine{vault: vault, runner: func(_ context.Context, c store.Connection, _ string, output io.Writer, _ func(io.WriteCloser), _ func(ssh.PublicKey) error) (*int, error) {
		if len(c.Environment) != 1 || c.Environment[0].Name != "TOKEN" || string(c.Environment[0].Value) != "private-token" {
			return nil, errors.New("valid admitted environment was changed")
		}
		plaintext = c.Environment[0].Value
		for _, part := range []string{"before pri", "vate-token after"} {
			if _, err := io.WriteString(output, part); err != nil {
				return nil, err
			}
		}
		code := 0
		return &code, nil
	}}
	host := &hostExecution{ctx: context.Background(), run: &runController{}}
	var output bytes.Buffer
	code, err := engine.runHost(host, store.Connection{JobID: "job", JobSecrets: []store.JobSecret{{Name: "TOKEN", Ciphertext: vault.Seal("job:job:env:TOKEN", []byte("private-token"))}}}, "echo fixture", &output, func() {}, func(ssh.PublicKey) error { return nil })
	if err != nil || code == nil || *code != 0 || output.String() != "before [REDACTED] after" {
		t.Fatalf("valid execution lost its result or masking: code=%v err=%v output=%q", code, err, output.String())
	}
	if !bytes.Equal(plaintext, make([]byte, len("private-token"))) {
		t.Fatal("decrypted secret survived runner completion")
	}
}

type failedSecretOutput struct{ err error }

func (w failedSecretOutput) Write([]byte) (int, error) { return 0, w.err }

func TestBufferedSecretPrefixFlushFailureCannotBecomeSuccessfulExecution(t *testing.T) {
	failure := errors.New("output storage unavailable")
	engine := &Engine{runner: func(_ context.Context, _ store.Connection, _ string, output io.Writer, _ func(io.WriteCloser), _ func(ssh.PublicKey) error) (*int, error) {
		if _, err := io.WriteString(output, "priv"); err != nil {
			return nil, err
		}
		code := 0
		return &code, nil
	}}
	host := &hostExecution{ctx: context.Background(), run: &runController{}}
	_, err := engine.runHost(host, store.Connection{Environment: []secrets.Variable{{Name: "TOKEN", Value: []byte("private-token")}}}, "echo fixture", failedSecretOutput{failure}, func() {}, func(ssh.PublicKey) error { return nil })
	if !errors.Is(err, failure) {
		t.Fatalf("final output failure was hidden: %v", err)
	}
}
