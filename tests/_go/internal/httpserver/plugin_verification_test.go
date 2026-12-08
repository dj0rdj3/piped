package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"piped/internal/httpserver/response"
	"piped/internal/plugins"
	"piped/internal/store"
)

func TestPluginConnectionTransportsRejectNullCertificateChoicesBeforePrivilegedWork(t *testing.T) {
	reached := 0
	manager, err := plugins.New(context.Background(), plugins.Config{Authorize: func(context.Context, store.Actor, string) error {
		reached++
		return store.ErrForbidden
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := &Server{config: Config{Plugins: manager}}
	for _, handler := range []func(http.ResponseWriter, *http.Request, store.Actor) error{server.savePluginSecrets, server.testPluginConnection, server.previewPlugin} {
		for _, policy := range []string{"null", `{"pve":null}`, `{"pve":"false"}`, `{"pve":0}`} {
			request := httptest.NewRequest("POST", "http://127.0.0.1/", strings.NewReader(`{"version":1,"verify_certificates":`+policy+`}`))
			request.Header.Set("Content-Type", "application/json")
			request.SetPathValue("plugin", "fixture")
			request.SetPathValue("action", "preview")
			err := handler(httptest.NewRecorder(), request, store.Actor{})
			if err == nil || response.PublicError(err).Status != 400 || reached != 0 {
				t.Fatal("invalid certificate choice reached privileged work", policy, reached, err)
			}
		}
	}
}
