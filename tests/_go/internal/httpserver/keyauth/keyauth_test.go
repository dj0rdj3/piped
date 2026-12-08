package keyauth

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"piped/internal/access"
	"testing"
	"time"

	"piped/internal/store"
)

func TestStorageTimeoutDoesNotInvalidateBearerKey(t *testing.T) {
	handler := New(Config{
		Origin: "http://127.0.0.1:8080", Listen: "127.0.0.1:8080",
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		ClientIP: func(*http.Request) string { return "127.0.0.1" },
		Allow:    func(string, time.Time) bool { return true },
		Resolve: func(context.Context, string) (store.Actor, error) {
			return store.Actor{}, context.DeadlineExceeded
		},
	}, func(http.ResponseWriter, *http.Request, store.Actor) {
		t.Fatal("timed out authentication reached a privileged handler")
	})
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/me", nil)
	request.Header.Set("Authorization", "Bearer existing-valid-key")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") == "" {
		t.Fatal("transient storage timeout did not return a retryable failure", response.Code)
	}
	if response.Header().Get("WWW-Authenticate") != "" {
		t.Fatal("database timeout falsely reported an invalid token")
	}
}

func TestPerKeyLimitCannotBeBypassedWithAnotherClientAddress(t *testing.T) {
	checks := []string{}
	handler := New(Config{Origin: "http://127.0.0.1:8080", Listen: "127.0.0.1:8080", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ClientIP: func(*http.Request) string { return "192.0.2.1" },
		Allow:    func(key string, _ time.Time) bool { checks = append(checks, key); return key != "key:fixture-hash" },
		Resolve: func(context.Context, string) (store.Actor, error) {
			return store.Actor{Identity: access.KeyIdentity{Hash: "fixture-hash"}}, nil
		},
	}, func(http.ResponseWriter, *http.Request, store.Actor) {
		t.Fatal("limited key reached protected handler")
	})
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/me", nil)
	request.Header.Set("Authorization", "Bearer valid-key")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != 429 || response.Header().Get("Retry-After") != "60" || len(checks) != 2 || checks[0] != "ip:192.0.2.1" || checks[1] != "key:fixture-hash" {
		t.Fatal("key limit lost identity or retry contract", response.Code, checks)
	}
}
