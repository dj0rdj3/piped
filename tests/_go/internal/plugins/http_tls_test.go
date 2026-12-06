package plugins

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestHTTPSCertificateBypassIsApprovedAndConnectionScoped(t *testing.T) {
	manifest := connectionManifest()
	manifest.Connections[0].ID = "verified"
	unverified := manifest.Connections[0]
	unverified.ID, unverified.InsecureSkipVerify = "unverified", true
	manifest.Connections = append(manifest.Connections, unverified)
	m, _, actor, _ := secretFixture(t, manifest)
	var requests, redirected atomic.Int64
	var redirect atomic.Bool
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirected.Add(1)
	}))
	defer target.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/inventory" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("unexpected broker request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if redirect.Load() {
			w.Header().Set("Location", target.URL)
			w.WriteHeader(http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, `{"data":"fixture"}`)
	}))
	defer server.Close()
	ctx := context.Background()
	address, token := server.URL, "fixture-token"
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "address", Value: &address}, {Name: "token", Value: &token}}); err != nil {
		t.Fatal(err)
	}
	call := &invocation{entry: m.entries[0], actor: actor}
	verified := json.RawMessage(`{"connection":"verified","path":"/inventory"}`)
	insecure := json.RawMessage(`{"connection":"unverified","path":"/inventory"}`)
	if _, err := m.httpRequest(ctx, call, verified); err == nil || requests.Load() != 0 {
		t.Fatal("default connection accepted an untrusted certificate", err)
	}
	response, err := m.httpRequest(ctx, call, insecure)
	if err != nil || string(response.Body) != `{"data":"fixture"}` || requests.Load() != 1 {
		t.Fatal("approved bypass did not accept an untrusted certificate", response, err)
	}
	if _, err := m.httpRequest(ctx, call, verified); err == nil || requests.Load() != 1 {
		t.Fatal("bypass changed another connection's certificate policy", err)
	}
	if _, err := m.httpRequest(ctx, call, json.RawMessage(`{"connection":"verified","path":"/inventory","insecure_skip_verify":true}`)); err == nil || requests.Load() != 1 {
		t.Fatal("guest input changed the approved TLS policy", err)
	}

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	verifiedTLS := m.httpClient.Transport.(*http.Transport).TLSClientConfig
	verifiedTLS.RootCAs, verifiedTLS.ServerName = roots, "wrong-host.invalid"
	m.insecureHTTPClient.Transport.(*http.Transport).TLSClientConfig.ServerName = "wrong-host.invalid"
	if _, err := m.httpRequest(ctx, call, verified); err == nil || requests.Load() != 1 {
		t.Fatal("default connection accepted a certificate hostname mismatch", err)
	}
	if _, err := m.httpRequest(ctx, call, insecure); err != nil || requests.Load() != 2 {
		t.Fatal("approved bypass did not accept a certificate hostname mismatch", err)
	}
	verifiedTLS.ServerName = ""
	if _, err := m.httpRequest(ctx, call, verified); err != nil || requests.Load() != 3 {
		t.Fatal("valid trusted certificate rejected", err)
	}
	redirect.Store(true)
	if _, err := m.httpRequest(ctx, call, insecure); err == nil || redirected.Load() != 0 {
		t.Fatal("certificate bypass allowed a redirect", err)
	}
	plainHTTP := "http://127.0.0.1:8006"
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 1, []SecretChange{{Name: "address", Value: &plainHTTP}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.httpRequest(ctx, call, insecure); err == nil || requests.Load() != 4 {
		t.Fatal("certificate bypass allowed a plaintext HTTP origin", err)
	}
}
