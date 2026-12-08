package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"piped/internal/access"
	"strings"
	"testing"
	"time"

	"piped/internal/auth"
	"piped/internal/store"
)

type cleanupLogWriter struct{ messages chan string }

func (w cleanupLogWriter) Write(data []byte) (int, error) {
	w.messages <- string(data)
	return len(data), nil
}

func TestFailedLogoutDoesNotClaimSessionWasRevoked(t *testing.T) {
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "data", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	s := &Server{auth: &auth.Service{Store: db}, cookieName: "piped_session"}
	req := httptest.NewRequest("POST", "/", nil)
	req.AddCookie(&http.Cookie{Name: "piped_session", Value: strings.Repeat("a", 43)})
	w := httptest.NewRecorder()
	if err := s.logout(w, req, store.Actor{}); err == nil || w.Header().Get("Set-Cookie") != "" {
		t.Fatal("failed session revocation reported successful logout", err)
	}
}

func TestSessionCleanupReportsBothStorageFailuresAndJoinsCancellation(t *testing.T) {
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "data", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	logs := make(chan string, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { Cleanup(ctx, db, slog.New(slog.NewTextHandler(cleanupLogWriter{logs}, nil))); close(done) }()
	for _, expected := range []string{"session cleanup failed", "API key cleanup failed"} {
		select {
		case line := <-logs:
			if !strings.Contains(line, expected) {
				t.Fatal("cleanup lost actionable storage failure", line)
			}
		case <-time.After(time.Second):
			t.Fatal("cleanup swallowed storage failure", expected)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled cleanup retained worker")
	}
}

func TestFailedAPIKeyRevocationCannotClaimSuccess(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "private", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	authentication := auth.New(db)
	hash, err := authentication.Hasher.Hash("fixture-admin-password")
	if err != nil {
		t.Fatal(err)
	}
	user, err := db.InitAdmin(ctx, "admin", hash)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.CreateSession(ctx, user, "fixture-session", time.Now().Unix(), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("private revocation storage failure")
	repository := &failedRevocationRepository{Repository: db, failure: failure}
	authentication.Store = repository
	server := &Server{auth: authentication, limiter: newRateLimiter(10, time.Minute)}
	request := httptest.NewRequest("POST", "/", strings.NewReader(`{"current_password":"fixture-admin-password"}`))
	request.Header.Set("Content-Type", "application/json")
	request.SetPathValue("id", "fixture-key")
	response := httptest.NewRecorder()
	err = server.revokeAPIKey(response, request, access.Authenticated(user, access.SessionIdentity{Hash: "fixture-session"}))
	if !repository.reached || !errors.Is(err, failure) || response.Code == http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatal("failed revocation reported success", response.Code, err)
	}
}

// Reauthentication uses real storage. Only the following revocation fails, so
// the regression proves that the handler cannot acknowledge a failed mutation.
type failedRevocationRepository struct {
	auth.Repository
	failure error
	reached bool
}

func (repository *failedRevocationRepository) RevokeUserAPIKey(context.Context, store.Actor, string) error {
	repository.reached = true
	return repository.failure
}
