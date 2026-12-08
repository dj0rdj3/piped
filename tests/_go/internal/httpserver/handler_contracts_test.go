package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"piped/internal/access"
	"strings"
	"testing"
	"time"

	"piped/internal/execution"
	"piped/internal/httpserver/response"
	"piped/internal/notifications"
	"piped/internal/plugins"
	"piped/internal/store"
)

func TestMutationHandlersRejectInvalidBodiesBeforeCallingServices(t *testing.T) {
	s := &Server{}
	handlers := map[string]func(http.ResponseWriter, *http.Request, store.Actor) error{
		"create account": s.createUser, "delete account": s.deleteUser, "password": s.changePassword,
		"create key": s.createAPIKey, "revoke key": s.revokeAPIKey, "login": s.login,
		"create credential": s.createCredential, "rename credential": s.renameCredential, "delete credential": s.deleteCredential,
		"save host": s.saveHost, "delete host": s.deleteHost, "save job": s.saveJob, "delete job": s.deleteJob,
		"save notification": s.saveNotification, "delete notification": s.deleteNotification,
		"start run": s.startRun, "terminal input": s.runInput, "host approval": s.approveRunHost,
		"invoke plugin": s.invokePlugin, "plugin secrets": s.savePluginSecrets,
	}
	for name, handler := range handlers {
		t.Run(name, func(t *testing.T) {
			for _, body := range []string{"{", "null", "[]", "{} {}", `{"unknown_fixture_field":true}`} {
				request := httptest.NewRequest("POST", "http://127.0.0.1/", strings.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				request.SetPathValue("id", "2")
				err := handler(httptest.NewRecorder(), request, store.Actor{User: store.User{ID: 1}})
				if err == nil || response.PublicError(err).Status != 400 {
					t.Fatal("invalid body reached privileged work", body, err)
				}
			}
		})
	}
}

func TestNotificationFailuresDoNotDiscloseWrappedPrivateContext(t *testing.T) {
	for _, tc := range []struct {
		err     error
		status  int
		message string
	}{
		{&notifications.InputError{Message: "Use an endpoint"}, 400, "Use an endpoint"},
		{store.ErrNotificationChanged, 409, "notification target changed; refresh and try again"},
		{store.ErrNotFound, 404, "notification target not found"},
		{errors.New("private storage cause"), 500, "request failed; try again"},
	} {
		public := response.PublicError(notificationFailure(fmt.Errorf("private-token: %w", tc.err)))
		if public.Status != tc.status || public.Message != tc.message {
			t.Fatal("notification error disclosed private details", public)
		}
	}
}

func TestPaginationPreservesStorageFailures(t *testing.T) {
	sentinel := errors.New("private read failure")
	read := func(context.Context, store.Actor, store.ListRequest) (store.Page[string], error) {
		return store.Page[string]{}, sentinel
	}
	err := listResponse(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), store.Actor{}, "items", read, nil)
	if !errors.Is(err, sentinel) {
		t.Fatal("storage failure was swallowed", err)
	}
}

func TestSensitiveMutationsRespectAuthenticationBudgetBeforePasswordWork(t *testing.T) {
	s := &Server{limiter: newRateLimiter(0, time.Minute)}
	req := httptest.NewRequest("POST", "/", nil)
	w := httptest.NewRecorder()
	err := s.reauthenticate(w, req, store.Actor{User: store.User{Username: "admin"}}, "fixture-password")
	if err == nil || response.PublicError(err).Status != 429 || w.Header().Get("Retry-After") != "900" {
		t.Fatal("reauthentication skipped attempt limit", err)
	}
}

type executionHandlerFixture struct {
	executionTransport
	input   func(context.Context, store.Actor, execution.InputRequest) error
	cancel  func(context.Context, store.Actor, execution.HostRequest) error
	runtime func(context.Context, store.Actor) (execution.RuntimeStatus, error)
}

func (f executionHandlerFixture) Input(ctx context.Context, actor store.Actor, r execution.InputRequest) error {
	return f.input(ctx, actor, r)
}
func (f executionHandlerFixture) Cancel(ctx context.Context, actor store.Actor, r execution.HostRequest) error {
	return f.cancel(ctx, actor, r)
}
func (f executionHandlerFixture) Runtime(ctx context.Context, actor store.Actor) (execution.RuntimeStatus, error) {
	return f.runtime(ctx, actor)
}

func TestExecutionHandlersDeliverOneCommandToTheSelectedHost(t *testing.T) {
	actor := store.Actor{User: store.User{ID: 7}, Identity: access.SessionIdentity{Hash: "fixture-session"}}
	inputCalls, cancelCalls := 0, 0
	s := &Server{executions: executionHandlerFixture{
		input: func(ctx context.Context, a store.Actor, r execution.InputRequest) error {
			inputCalls++
			if a.SessionHash() != actor.SessionHash() || a.ID != actor.ID || ctx.Err() != nil || r.RunID != "selected-run" || r.HostID != "selected-host" || r.Data != "fixture\r" {
				t.Error("input was delivered with wrong identity, target, or bytes", a, r)
			}
			return nil
		},
		cancel: func(ctx context.Context, a store.Actor, r execution.HostRequest) error {
			cancelCalls++
			if a.SessionHash() != actor.SessionHash() || ctx.Err() != nil || r.RunID != "selected-run" || r.HostID != "selected-host" {
				t.Error("cancel was delivered to wrong identity or target", a, r)
			}
			return nil
		},
	}}
	for _, operation := range []string{"input", "cancel"} {
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"data":"fixture\r"}`))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("run", "selected-run")
		req.SetPathValue("host", "selected-host")
		w := httptest.NewRecorder()
		var err error
		if operation == "input" {
			err = s.runInput(w, req, actor)
		} else {
			err = s.cancelRunHost(w, req, actor)
		}
		if err != nil || w.Code != 204 {
			t.Fatal("accepted terminal command lost its HTTP acknowledgement", operation, w.Code, err)
		}
	}
	if inputCalls != 1 || cancelCalls != 1 {
		t.Fatal("terminal command was retried or lost", inputCalls, cancelCalls)
	}
}

func TestRuntimeHandlerPreservesServiceFailureWithoutExposingPrivateCause(t *testing.T) {
	s := &Server{executions: executionHandlerFixture{runtime: func(context.Context, store.Actor) (execution.RuntimeStatus, error) {
		return execution.RuntimeStatus{}, errors.New("private-runtime-fixture")
	}}}
	err := s.runtimeStatus(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), store.Actor{})
	public := response.PublicError(err)
	if public.Status != 500 || strings.Contains(public.Message, "private-runtime-fixture") {
		t.Fatal("runtime failure was swallowed or exposed", err)
	}
}

func TestPluginReadHandlersPreserveFreshAuthorizationFailure(t *testing.T) {
	manager, err := plugins.New(context.Background(), plugins.Config{Authorize: func(context.Context, store.Actor, string) error { return store.ErrUnauthorized }})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	s := &Server{config: Config{Plugins: manager}}
	for _, handler := range []func(http.ResponseWriter, *http.Request, store.Actor) error{s.listPlugins, s.pluginSecrets, s.pluginActionStatus} {
		w := httptest.NewRecorder()
		err := handler(w, httptest.NewRequest("GET", "/", nil), store.Actor{})
		if !errors.Is(err, store.ErrUnauthorized) || w.Body.Len() != 0 {
			t.Fatal("plugin handler disclosed data after authorization failure", err)
		}
	}
}

func TestServerConstructorRejectsUntrustedConfigurationBeforeExposingRoutes(t *testing.T) {
	handler, err := New(nil, Config{Origin: "http://untrusted.example", Listen: "0.0.0.0:8080"})
	if err == nil || handler != nil {
		t.Fatal("untrusted cleartext network configuration exposed application routes")
	}
}
