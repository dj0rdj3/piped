package response

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"piped/internal/auth"
	"piped/internal/credentials"
	"piped/internal/execution"
	"piped/internal/hosts"
	"piped/internal/jobs"
	"piped/internal/notifications"
	"piped/internal/store"
)

func TestWrappedErrorsExposeOnlyTheirPublicContract(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		status  int
		message string
	}{
		{"password", auth.ErrPassword, 400, "password must contain 8-128 characters"},
		{"username", auth.ErrUsername, 400, "username must be 3-64 lowercase letters, digits, dots, underscores, or hyphens"},
		{"busy", auth.ErrBusy, 503, "authentication is busy; try again shortly"},
		{"credentials", auth.ErrCredentials, 401, "invalid username or password"},
		{"deadline", context.DeadlineExceeded, 503, "request timed out; try again"},
		{"key input", auth.ErrAPIKeyInput, 400, "use a name, valid scopes, and a supported expiry"},
		{"unknown", errors.New("private database cause"), 500, "request failed; try again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			public := PublicError(fmt.Errorf("private-user:private-token: %w", tc.err))
			if public.Status != tc.status || public.Error() != tc.message {
				t.Fatalf("unsafe public error: %+v", public)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		err     error
		convert func(error) error
		status  int
		message string
	}{
		{"credential input", &credentials.InputError{Message: "Use an SSH key"}, CredentialFailure, 400, "Use an SSH key"},
		{"credential busy", credentials.ErrBusy, CredentialFailure, 503, "key processing is busy; try again"},
		{"host input", &hosts.InputError{Message: "Use a valid host"}, HostFailure, 400, "Use a valid host"},
		{"job input", &jobs.InputError{Message: "Use a script"}, JobFailure, 400, "Use a script"},
		{"notification input", &notifications.InputError{Message: "Use an endpoint"}, func(err error) error { return PublicError(err) }, 400, "Use an endpoint"},
		{"host conflict", store.ErrHostChanged, HostFailure, 409, "host changed; refresh and try again"},
		{"execution input", execution.ErrInput, ExecutionFailure, 400, "invalid execution request"},
		{"credential name", store.ErrCredentialName, CredentialFailure, 409, "credential name already exists"},
		{"missing credential", store.ErrNotFound, CredentialFailure, 404, "credential not found"},
		{"host credential", store.ErrHostCredential, HostFailure, 400, "SSH key credential not found"},
		{"missing job", store.ErrNotFound, JobFailure, 404, "job not found"},
		{"credential in use", store.ErrCredentialInUse, CredentialFailure, 409, "credential is assigned to a host; reassign or remove the host first"},
		{"private credential cause", errors.New("private cause"), CredentialFailure, 500, "request failed; try again"},
		{"private host cause", errors.New("private cause"), HostFailure, 500, "request failed; try again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			converted := tc.convert(fmt.Errorf("private-user:private-token: %w", tc.err))
			public := PublicError(converted)
			if public.Status != tc.status || public.Message != tc.message {
				t.Fatalf("unsafe resource error: %+v", public)
			}
		})
	}
}

func TestErrorResponsesHidePrivateCausesAndMarkRetryableFailures(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	w := httptest.NewRecorder()
	WriteError(w, errors.New("private-driver-secret"), logger)
	if w.Code != 500 || strings.Contains(w.Body.String(), "private-driver-secret") || !strings.Contains(logs.String(), "private-driver-secret") {
		t.Fatal("private failure was leaked or lost from server diagnostics")
	}
	w = httptest.NewRecorder()
	WriteError(w, context.DeadlineExceeded, logger)
	if w.Code != 503 || w.Header().Get("Retry-After") != "2" || w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatal("retryable failure did not preserve the HTTP contract")
	}
	public := Fail(422, "Public fixture message")
	if PublicError(public).Error() != "Public fixture message" {
		t.Fatal("explicit public error was changed")
	}
}
