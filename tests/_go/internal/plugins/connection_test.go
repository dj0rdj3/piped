package plugins

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"piped/internal/access"
	"strings"
	"testing"

	"piped/internal/problem"
	"piped/internal/store"
)

func connectionTestManifest() Manifest {
	value := connectionManifest()
	value.ConnectionTest = "connection-test"
	value.Actions = append(value.Actions, "connection-test")
	value.Secrets = append(value.Secrets, "identity", "other")
	value.Connections[0].AuthorizationUsernameSecret = "identity"
	value.Connections[0].AuthorizationSeparator = "="
	return value
}

func TestDraftConnectionUsesOnlyCurrentValuesAndPreservesSavedState(t *testing.T) {
	m, db, actor, _ := secretFixture(t, connectionTestManifest())
	ctx := context.Background()
	address, token, identity := "https://saved.invalid", "saved-token", "saved-user"
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "address", Value: &address}, {Name: "token", Value: &token}, {Name: "identity", Value: &identity}}); err != nil {
		t.Fatal(err)
	}
	// Grants are present and storage works; the connection-test boundary must be
	// what prevents the adversarial guest's write and secret-read attempts.
	e := m.entries[0]
	e.Manifest.Capabilities = append(e.Manifest.Capabilities, "storage:read", "storage:write", "hosts:read", "hosts:write", "credentials:read", "schedule:write", "notifications:send")
	m.config.DataDirectory = filepath.Join(t.TempDir(), "files")
	if err := m.openStorage(e); err != nil {
		t.Fatal(err)
	}
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/inventory" || r.Header.Get("Authorization") != "Bearer current-user=current-token" {
			t.Error("connection ignored current values")
			w.WriteHeader(401)
			return
		}
		// Even a provider reflecting credentials must not return them to native UI.
		_, _ = io.WriteString(w, `{"private":"current-token"}`)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	m.httpClient.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
	currentAddress, currentToken, currentIdentity := server.URL, "current-token", "current-user"
	changes := []SecretChange{{Name: "address", Value: &currentAddress}, {Name: "token", Value: &currentToken}, {Name: "identity", Value: &currentIdentity}}
	if err := m.TestConnection(ctx, actor, "fixture", 1, changes); err != nil || requests != 1 {
		t.Fatal("draft connection", err, requests)
	}
	metadata, err := m.SecretMetadata(ctx, actor, "fixture")
	if err != nil || metadata.Version != 1 || len(metadata.Names) != 3 {
		t.Fatal("test saved drafts", metadata, err)
	}
	value, err := db.PluginSecret(ctx, actor, "fixture", "token")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := m.config.Vault.Open(secretPurpose("fixture", "token"), value)
	if err != nil || string(plain) != token {
		t.Fatal("test replaced saved token", err)
	}
	clear(plain)
	files, err := storageNames(e.storage)
	if err != nil || len(files) != 0 {
		t.Fatal("test wrote plugin files", files, err)
	}
	// Unchanged fields use their saved value; removal explicitly suppresses it.
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 1, []SecretChange{{Name: "address", Value: &currentAddress}, {Name: "identity", Value: &currentIdentity}}); err != nil {
		t.Fatal(err)
	}
	if err := m.TestConnection(ctx, actor, "fixture", 2, []SecretChange{{Name: "token", Value: &currentToken}, {Name: "address"}}); err != nil || requests != 2 {
		t.Fatal("saved fallback failed", err, requests)
	}
	if err := m.TestConnection(ctx, actor, "fixture", 2, []SecretChange{{Name: "token", Remove: true}}); err == nil || strings.Contains(err.Error(), "private connection diagnostics") || requests != 2 {
		t.Fatal("removed field used saved value or exposed guest output", err, requests)
	}
	injected := "current-token\r\nInjected: true"
	if err := m.TestConnection(ctx, actor, "fixture", 2, []SecretChange{{Name: "token", Value: &injected}}); err == nil || strings.Contains(err.Error(), injected) || requests != 2 {
		t.Fatal("draft header injection reached provider or escaped", err)
	}
	if err := m.TestConnection(ctx, actor, "fixture", 1, changes); !errors.Is(err, store.ErrPluginSecretsChanged) {
		t.Fatal("stale test used changed saved fields", err)
	}
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if err := m.TestConnection(ctx, actor, "fixture", 2, changes); !errors.Is(err, store.ErrUnauthorized) || requests != 2 {
		t.Fatal("revoked test reached provider", err)
	}
}

func TestDraftConnectionRejectsInvalidOrUnavailableInputs(t *testing.T) {
	m, db, actor, _ := secretFixture(t, connectionTestManifest())
	ctx := context.Background()
	value := "draft"
	if _, err := m.Invoke(ctx, actor, "fixture", "connection-test", json.RawMessage(`{}`)); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("connection action bypassed the private snapshot endpoint", err)
	}
	m.entries[0].Manifest.ConnectionTest = "echo"
	for _, value := range []string{"x", strings.Repeat("x", 4096)} {
		if err := m.TestConnection(ctx, actor, "fixture", 0, []SecretChange{{Name: "token", Value: &value}}); err != nil {
			t.Fatal("valid connection value boundary rejected", err)
		}
	}
	m.entries[0].Manifest.ConnectionTest = "connection-test"
	for _, changes := range [][]SecretChange{
		make([]SecretChange, 17), {{Name: "unknown", Value: &value}}, {{Name: "other", Value: &value}},
		{{Name: "token", Value: &value}, {Name: "token", Remove: true}}, {{Name: "token", Value: &value, Remove: true}},
	} {
		if err := m.TestConnection(ctx, actor, "fixture", 0, changes); err == nil {
			t.Fatal("invalid changes accepted")
		} else if failure, ok := problem.As(err); !ok || failure.Kind() != problem.Invalid {
			t.Fatal("invalid changes returned the wrong failure", err)
		}
	}
	for _, value := range []string{"", strings.Repeat("x", 4097), "has\x00nul", string([]byte{255})} {
		if err := m.TestConnection(ctx, actor, "fixture", 0, []SecretChange{{Name: "token", Value: &value}}); err == nil || strings.Contains(err.Error(), value) && value != "" {
			t.Fatal("invalid value accepted or exposed", err)
		}
	}
	if err := m.TestConnection(ctx, actor, "fixture", -1, nil); err == nil {
		t.Fatal("negative version accepted")
	}
	scheduled := actor
	scheduled.Identity = access.ScheduleIdentity{Configuration: "fixture"}
	// The ordinary authorizer must reject an invented scheduled actor.
	if err := m.TestConnection(ctx, scheduled, "fixture", 0, nil); err == nil {
		t.Fatal("invented schedule accepted")
	}
	m.entries[0].Manifest.ConnectionTest = ""
	if err := m.TestConnection(ctx, actor, "fixture", 0, nil); err == nil {
		t.Fatal("undeclared test accepted")
	}
	if _, err := m.invoke(ctx, actor, "fixture", "echo", json.RawMessage(`{}`), &store.PluginConnectionSnapshot{Secrets: map[string][]byte{}}); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("drafts attached to ordinary action", err)
	}
	m.entries[0].Manifest.ConnectionTest = "loop"
	if err := m.TestConnection(ctx, actor, "fixture", 0, nil); err == nil {
		t.Fatal("sandbox timeout lost")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.TestConnection(ctx, actor, "fixture", 0, nil); err == nil {
		t.Fatal("closed storage accepted")
	}
}

func TestConnectionActionMustBeDeclaredAndUntracked(t *testing.T) {
	value := connectionTestManifest()
	if err := value.validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Manifest){
		func(value *Manifest) { value.ConnectionTest = "missing" },
		func(value *Manifest) { value.Connections = nil },
		func(value *Manifest) { value.Reports = []string{value.ConnectionTest} },
	} {
		invalid := value
		change(&invalid)
		if invalid.validate() == nil {
			t.Fatal("invalid connection test declaration accepted")
		}
	}
}
