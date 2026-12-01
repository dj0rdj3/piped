package execution

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"testing"

	"golang.org/x/crypto/ssh"
	"piped/internal/store"
)

func TestCorruptSSHAuthenticationMaterialNeverProducesAuthMethod(t *testing.T) {
	f := newFixture(t, "sequential", false)
	for _, tc := range []struct {
		name       string
		connection store.Connection
	}{
		{"corrupt password", store.Connection{Host: store.Host{ID: "host"}, Password: []byte("damaged")}},
		{"corrupt credential", store.Connection{Host: store.Host{CredentialID: "fixture"}, Credential: []byte("damaged")}},
		{"invalid envelope", store.Connection{Host: store.Host{CredentialID: "fixture"}, Credential: f.vault.Seal("credential:fixture:secret", []byte("not JSON"))}},
		{"invalid unprotected key", store.Connection{Host: store.Host{CredentialID: "fixture"}, Credential: f.vault.Seal("credential:fixture:secret", []byte(`{"private_key":"invalid"}`))}},
		{"invalid protected key", store.Connection{Host: store.Host{CredentialID: "fixture"}, Credential: f.vault.Seal("credential:fixture:secret", []byte(`{"private_key":"invalid","passphrase":"fixture"}`))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if method, err := f.engine.authentication(tc.connection); err == nil || method != nil {
				t.Fatal("invalid SSH material became an authentication method")
			}
			if code, err := f.engine.runSSH(context.Background(), tc.connection, "must-not-run", io.Discard, func(io.WriteCloser) { t.Fatal("invalid secret reached terminal") }, func(ssh.PublicKey) error { t.Fatal("invalid secret reached transport"); return nil }); err == nil || code != nil {
				t.Fatal("invalid material started SSH")
			}
		})
	}
}

func TestUnprotectedSSHPrivateKeyCanAuthenticateWithoutLosingBinding(t *testing.T) {
	f := newFixture(t, "sequential", false)
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(map[string]string{"private_key": string(pem.EncodeToMemory(block))})
	if err != nil {
		t.Fatal(err)
	}
	connection := store.Connection{Host: store.Host{CredentialID: "fixture"}, Credential: f.vault.Seal("credential:fixture:secret", envelope)}
	method, err := f.engine.authentication(connection)
	if err != nil {
		t.Fatal(err)
	}
	server := newSSHFixture(t, signer.PublicKey())
	client, err := ssh.Dial("tcp", server.listener.Addr().String(), &ssh.ClientConfig{User: "fixture", Auth: []ssh.AuthMethod{method}, HostKeyCallback: ssh.FixedHostKey(server.signer.PublicKey())})
	if err != nil {
		t.Fatal("valid unprotected key failed authentication", err)
	}
	client.Close()
	if server.authentications.Load() == 0 {
		t.Fatal("fixture did not verify public-key authentication")
	}
	connection.Host.CredentialID = "other"
	if _, err := f.engine.authentication(connection); err == nil {
		t.Fatal("credential binding was lost")
	}
}

func TestSupervisorOutputCannotHidePersistenceFailures(t *testing.T) {
	for _, payload := range []string{"ordinary output", "prefix\x1epiped-fixture:42\x1fsuffix"} {
		writer := &controlOutput{output: failingTerminalWriter{}, marker: "\x1epiped-fixture:", group: make(chan int, 1)}
		if n, err := writer.Write([]byte(payload)); n != 0 || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal("supervisor framing swallowed output failure", n, err)
		}
	}
	// A failed prefix must not publish a process-group capability or consume data.
	var target bytes.Buffer
	writer := &controlOutput{output: &target, marker: "\x1epiped-fixture:", group: make(chan int, 1)}
	if _, err := writer.Write([]byte("healthy")); err != nil {
		t.Fatal(err)
	}
	if target.String() != "healthy" {
		t.Fatal("ordinary output changed")
	}
}
