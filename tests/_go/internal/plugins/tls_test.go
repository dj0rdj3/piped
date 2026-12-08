package plugins

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOperatorCAExtendsVerifiedConnectionsAndRejectsUnsafeFiles(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("missing broker credentials")
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer server.Close()
	directory := t.TempDir()
	filename := filepath.Join(directory, "homelab-ca.pem")
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(filename, certificate, 0644); err != nil {
		t.Fatal(err)
	}
	m, _, actor, _ := secretFixture(t, connectionManifest())
	ctx := context.Background()
	address, token := server.URL, "fixture-token"
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "address", Value: &address}, {Name: "token", Value: &token}}); err != nil {
		t.Fatal(err)
	}
	config := m.config
	config.CAFile = filename
	verified := fixtureManager(t, connectionManifest(), guest(t), config)
	response, err := verified.httpRequest(ctx, &invocation{entry: verified.entries[0], actor: actor}, json.RawMessage(`{"connection":"provider","path":"/inventory"}`))
	if err != nil || string(response.Body) != `{"ok":true}` {
		t.Fatal("private CA connection failed", response, err)
	}
	transport := verified.httpClient.Transport.(*http.Transport)
	if transport.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("private CA disabled peer verification")
	}
	transport.TLSClientConfig.ServerName = "wrong.example"
	if _, err := verified.httpRequest(ctx, &invocation{entry: verified.entries[0], actor: actor}, json.RawMessage(`{"connection":"provider","path":"/inventory"}`)); err == nil {
		t.Fatal("private CA disabled hostname checks")
	}
	if roots, err := trustedRoots(""); err != nil || roots != nil {
		t.Fatal("empty CA setting", err)
	}
	for _, name := range []string{"relative.pem", filepath.Join(directory, "missing"), directory} {
		if _, err := trustedRoots(name); err == nil {
			t.Fatal("unsafe CA selection accepted", name)
		}
	}
	link := filepath.Join(directory, "link.pem")
	if err := os.Symlink(filename, link); err != nil {
		t.Fatal(err)
	}
	if _, err := trustedRoots(link); err == nil {
		t.Fatal("symlink CA accepted")
	}
	if err := os.Chmod(filename, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := trustedRoots(filename); err == nil {
		t.Fatal("writable CA accepted")
	}
	if err := os.Chmod(filename, 0600); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"not a PEM certificate", strings.Repeat("x", 1024*1024+1)} {
		if err := os.WriteFile(filename, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(ctx, Config{CAFile: filename}); err == nil {
			t.Fatal("invalid CA configuration accepted")
		}
	}
}
