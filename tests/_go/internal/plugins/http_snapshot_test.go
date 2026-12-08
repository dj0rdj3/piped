package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"piped/internal/store"
	"strings"
	"sync/atomic"
	"testing"
)

type snapshotTransport func(*http.Request) (*http.Response, error)

func (f snapshotTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestBrokerNeverMixesOriginAndTokenDuringConcurrentConnectionEdits(t *testing.T) {
	m, _, actor, _ := secretFixture(t, connectionManifest())
	ctx := context.Background()
	firstAddress, firstToken := "https://first.invalid", "first-token"
	secondAddress, secondToken := "https://second.invalid", "second-token"
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "address", Value: &firstAddress}, {Name: "token", Value: &firstToken}}); err != nil {
		t.Fatal(err)
	}
	var mixed atomic.Bool
	m.httpClient = &http.Client{Transport: snapshotTransport(func(request *http.Request) (*http.Response, error) {
		expected := map[string]string{"first.invalid": "Bearer first-token", "second.invalid": "Bearer second-token"}
		if request.Header.Get("Authorization") != expected[request.URL.Host] {
			mixed.Store(true)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}
	finished := make(chan error, 1)
	go func() {
		for index := 0; index < 100; index++ {
			address, token := &firstAddress, &firstToken
			if index%2 == 0 {
				address, token = &secondAddress, &secondToken
			}
			if _, err := m.SaveSecrets(ctx, actor, "fixture", int64(index+1), []SecretChange{{Name: "address", Value: address}, {Name: "token", Value: token}}); err != nil {
				finished <- err
				return
			}
		}
		finished <- nil
	}()
	var requestErr error
	for index := 0; index < 200; index++ {
		call := &invocation{entry: m.entries[0], actor: actor}
		if _, err := m.httpRequest(ctx, call, json.RawMessage(`{"connection":"provider","path":"/inventory"}`)); err != nil {
			requestErr = err
			break
		}
	}
	if err := <-finished; err != nil || requestErr != nil {
		t.Fatal("concurrent fixture failed", err, requestErr)
	}
	if mixed.Load() {
		t.Fatal("broker sent a token to an origin from another saved version")
	}
}

func TestBrokerRequiresSavedSnapshotStorageAndFreshAuthority(t *testing.T) {
	m, db, actor, _ := secretFixture(t, connectionManifest())
	ctx := context.Background()
	call := &invocation{entry: m.entries[0], actor: actor}
	input := json.RawMessage(`{"connection":"provider","path":"/inventory"}`)
	savedStore, savedVault := m.config.Store, m.config.Vault
	m.config.Store = nil
	if _, err := m.httpRequest(ctx, call, input); err == nil {
		t.Fatal("broker ran without storage")
	}
	m.config.Store = savedStore
	m.config.Vault = nil
	if _, err := m.httpRequest(ctx, call, input); err == nil {
		t.Fatal("broker ran without vault")
	}
	m.config.Vault = savedVault
	// Even if an outer authorization check just succeeded, the snapshot must
	// reject a session revoked before its transaction.
	m.config.Authorize = func(context.Context, store.Actor, string) error { return nil }
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.httpRequest(ctx, call, input); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("snapshot accepted revoked session", err)
	}
}
