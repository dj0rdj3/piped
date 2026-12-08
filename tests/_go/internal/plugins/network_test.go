package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"piped/internal/store"
)

func TestDNSLookupValidationAndPrivateFailures(t *testing.T) {
	m, _, actor, _ := secretFixture(t, connectionManifest())
	var calls atomic.Int32
	m.lookupIP = func(_ context.Context, name string) ([]netip.Addr, error) {
		calls.Add(1)
		switch name {
		case "192.0.2.4":
			return []netip.Addr{netip.MustParseAddr("192.0.2.4")}, nil
		case "app.lab.test.":
			return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
		case "missing.lab.test.":
			return nil, &net.DNSError{IsNotFound: true, Err: "private lookup diagnostics"}
		case "empty":
			return nil, nil
		default:
			return nil, errors.New("private resolver details")
		}
	}
	call := &invocation{entry: m.entries[0], actor: actor}
	result, err := m.lookupHosts(context.Background(), call, json.RawMessage(`{"names":["app.lab.test","missing.lab.test.","empty","failed","192.0.2.4"]}`))
	if err != nil || len(result) != 5 || result[0].Status != "resolved" || result[1].Status != "missing" || result[2].Status != "missing" || result[3].Status != "unavailable" || result[4].Status != "resolved" {
		t.Fatal(result, err)
	}
	encoded, _ := json.Marshal(result)
	if strings.Contains(string(encoded), "private") {
		t.Fatal("resolver diagnostics escaped")
	}
	before := calls.Load()
	for _, input := range []string{`[]`, `{}`, `{"names":["bad/name"]}`, `{"names":["APP","app"]}`, `{"names":[""]}`, `{"names":["bad\\u0000name"]}`} {
		if _, err := m.lookupHosts(context.Background(), call, json.RawMessage(input)); err == nil {
			t.Fatal("invalid DNS request accepted", input)
		}
	}
	for _, names := range [][]string{make([]string, 1001), {strings.Repeat("a", 254)}} {
		data, _ := json.Marshal(map[string]any{"names": names})
		if _, err := m.lookupHosts(context.Background(), call, data); err == nil {
			t.Fatal("oversized DNS request accepted")
		}
	}
	if calls.Load() != before {
		t.Fatal("invalid request reached resolver")
	}
	m.config.Authorize = func(context.Context, store.Actor, string) error { return store.ErrForbidden }
	if _, err := m.lookupHosts(context.Background(), call, json.RawMessage(`{"names":["app"]}`)); !errors.Is(err, store.ErrForbidden) {
		t.Fatal(err)
	}
	var authorizations atomic.Int32
	m.config.Authorize = func(context.Context, store.Actor, string) error {
		if authorizations.Add(1) > 1 {
			return store.ErrUnauthorized
		}
		return nil
	}
	if _, err := m.lookupHosts(context.Background(), call, json.RawMessage(`{"names":["app.lab.test"]}`)); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("post-lookup authority not checked", err)
	}
	addresses, err := systemLookup(context.Background(), "192.0.2.4")
	if err != nil || len(addresses) != 1 || addresses[0].Unmap().String() != "192.0.2.4" {
		t.Fatal("system resolver literal", addresses, err)
	}
}

func TestNetworkWorkersJoinEveryOperation(t *testing.T) {
	var completed atomic.Int32
	runWorkers(1000, 16, func(int) { completed.Add(1) })
	if completed.Load() != 1000 {
		t.Fatal("worker operations not joined")
	}
	runWorkers(0, 16, func(int) { t.Error("empty work performed") })
}

func TestHTTPBatchProjectsOnlySelectedChildFields(t *testing.T) {
	m, db, actor, _ := secretFixture(t, connectionManifest())
	address, token := "https://fixture.invalid", "private-token"
	if _, err := m.SaveSecrets(context.Background(), actor, "fixture", 0, []SecretChange{{Name: "address", Value: &address}, {Name: "token", Value: &token}}); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	body := `{"parent":"must-not-reach","data":{"net0":"ip=192.0.2.10/24","secret":"must-not-reach"}}`
	m.httpClient = &http.Client{Transport: snapshotTransport(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer private-token" {
			t.Error("connection authorization missing")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	call := &invocation{entry: m.entries[0], actor: actor}
	input := json.RawMessage(`{"connection":"provider","paths":["/inventory","/inventory"],"root":["data"],"fields":["net0","parent","absent"]}`)
	responses, err := m.httpBatch(context.Background(), call, input)
	if err != nil || len(responses) != 2 || len(responses[0].Selected) != 1 || len(responses[0].Body) != 0 || responses[0].Error != "" {
		t.Fatal(responses, err)
	}
	if string(responses[0].Selected["net0"]) != `"ip=192.0.2.10/24"` {
		t.Fatal(responses[0])
	}
	encoded, _ := json.Marshal(responses)
	if strings.Contains(string(encoded), "must-not-reach") || strings.Contains(string(encoded), token) {
		t.Fatal("private/unselected data escaped")
	}
	before := requests.Load()
	for _, input := range []string{`[]`, `{}`, `{"connection":"missing","paths":["/inventory"],"fields":["a"]}`, `{"connection":"provider","paths":["/inventory","//evil.test/"],"fields":["a"]}`, `{"connection":"provider","paths":["/private"],"fields":["a"]}`, `{"connection":"provider","paths":["/inventory"],"fields":[""]}`} {
		if _, err := m.httpBatch(context.Background(), call, json.RawMessage(input)); err == nil {
			t.Fatal("invalid batch accepted", input)
		}
	}
	for _, override := range []map[string]any{{"paths": make([]string, 129)}, {"fields": make([]string, 129)}, {"root": make([]string, 9)}} {
		request := map[string]any{"connection": "provider", "paths": []string{"/inventory"}, "fields": []string{"net0"}}
		for key, value := range override {
			request[key] = value
		}
		encoded, _ := json.Marshal(request)
		if _, err := m.httpBatch(context.Background(), call, encoded); err == nil {
			t.Fatal("oversized batch accepted")
		}
	}
	if requests.Load() != before {
		t.Fatal("invalid batch performed requests")
	}
	for _, broken := range []string{`null`, `[]`, `{"data":null}`, `{"data":17}`, `not JSON`} {
		body = broken
		result, err := m.httpBatch(context.Background(), call, input)
		if err != nil || len(result) != 2 || result[0].Error != "request unavailable" || len(result[0].Selected) != 0 {
			t.Fatal("bad provider response not isolated", result, err)
		}
	}
	body = `{"data":{"net0":"` + strings.Repeat("a", 60000) + `"}}`
	large, _ := json.Marshal(map[string]any{"connection": "provider", "paths": []string{"/inventory", "/inventory", "/inventory", "/inventory", "/inventory"}, "root": []string{"data"}, "fields": []string{"net0"}})
	if _, err := m.httpBatch(context.Background(), call, large); err == nil {
		t.Fatal("oversized aggregate accepted")
	}
	savedStore, savedVault := m.config.Store, m.config.Vault
	m.config.Store = nil
	if _, err := m.httpBatch(context.Background(), call, input); err == nil {
		t.Fatal("batch ran without store")
	}
	m.config.Store = savedStore
	m.config.Vault = nil
	if _, err := m.httpBatch(context.Background(), call, input); err == nil {
		t.Fatal("batch ran without vault")
	}
	m.config.Vault = savedVault
	m.config.Authorize = func(context.Context, store.Actor, string) error { return store.ErrUnauthorized }
	if _, err := m.httpBatch(context.Background(), call, input); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("batch ignored revoked authority", err)
	}
	if err := db.DeleteSession(context.Background(), actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.httpBatch(context.Background(), call, input); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("snapshot ignored revoked actor", err)
	}
}

func TestJSONSelectionRootAndMissingFields(t *testing.T) {
	selected, err := selectHTTPFields([]byte(`{"a":123,"other":false}`), nil, []string{"a"})
	if err != nil || string(selected["a"]) != "123" || len(selected) != 1 {
		t.Fatal(selected, err)
	}
	if _, err := selectHTTPFields([]byte(`{"a":{}}`), []string{"missing"}, []string{"a"}); err == nil {
		t.Fatal("missing root accepted")
	}
}

func TestNetworkReadBrokersWorkInsidePreviewSandbox(t *testing.T) {
	for _, mode := range []string{"preview", "missing-dns-capability", "connection-test"} {
		t.Run(mode, func(t *testing.T) {
			value := connectionManifest()
			value.Actions = append(value.Actions, "network", "preview-network")
			value.Capabilities = append(value.Capabilities, "dns:lookup")
			value.Views[0].Components = []Component{{ID: "form", Type: "form", Label: "Save", Action: "echo", PreviewAction: "preview-network"}}
			if mode == "missing-dns-capability" {
				value.Capabilities = value.Capabilities[:len(value.Capabilities)-1]
			}
			if mode == "connection-test" {
				value.ConnectionTest = "network"
			}
			m, _, actor, _ := secretFixture(t, value)
			lookups := 0
			m.lookupIP = func(context.Context, string) ([]netip.Addr, error) {
				lookups++
				return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
			}
			m.httpClient = &http.Client{Transport: snapshotTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":{"public":"ok","private":"must-not-escape"}}`))}, nil
			})}
			address, token := "https://fixture.invalid", "token"
			changes := []SecretChange{{Name: "address", Value: &address}, {Name: "token", Value: &token}}
			if mode == "connection-test" {
				if err := m.TestConnection(context.Background(), actor, "fixture", 0, changes); err == nil || lookups != 0 {
					t.Fatal("connection test gained DNS access", err, lookups)
				}
				return
			}
			result, err := m.Preview(context.Background(), actor, "fixture", "preview-network", json.RawMessage(`{}`), 0, changes)
			if mode == "missing-dns-capability" {
				if err != nil || result.Error != "DNS unavailable" || lookups != 0 {
					t.Fatal("undeclared DNS grant used", result, err, lookups)
				}
				return
			}
			if err != nil || result.Error != "" || lookups != 1 {
				t.Fatal(result, err, lookups)
			}
			encoded, _ := json.Marshal(result)
			if !strings.Contains(string(encoded), "resolved") || !strings.Contains(string(encoded), "ok") || strings.Contains(string(encoded), "must-not-escape") {
				t.Fatal("preview network result invalid", string(encoded))
			}
			metadata, err := m.SecretMetadata(context.Background(), actor, "fixture")
			if err != nil || metadata.Version != 0 {
				t.Fatal("preview persisted drafts", metadata, err)
			}
		})
	}
}
