package update

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestUpdaterClientUsesPrivateTransportAndValidatesResponses(t *testing.T) {
	client := NewClient(t.TempDir(), "development")
	if err := client.client.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Fatal("client follows redirects", err)
	}
	if err := client.Start(context.Background(), "v1.0.1"); err == nil {
		t.Fatal("unavailable agent accepted update")
	}
	status, err := client.Status(context.Background())
	if err != nil || status.Managed || status.Current != "development" {
		t.Fatal(status, err)
	}
	client.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "http://updater/start" || r.Method != "POST" {
			t.Errorf("unexpected update request: %s %s", r.Method, r.URL)
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if string(data) != `{"version":"v1.0.1"}` {
			t.Errorf("wrong update request: %s", data)
		}
		return &http.Response{StatusCode: 202, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})
	if err := client.Start(context.Background(), "v1.0.1"); err != nil {
		t.Fatal(err)
	}
	client.client.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{")), Header: make(http.Header)}, nil
	})
	if _, err := client.Status(context.Background()); err == nil {
		t.Fatal("malformed agent status accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := client.Start(ctx, "v1.0.1"); err == nil {
		t.Fatal("cancelled update request accepted")
	}
	if err := client.Start(nil, "v1.0.1"); err == nil {
		t.Fatal("nil operation context accepted")
	}
}

func TestUpdaterClientDistinguishesSocketProblemsFromReleaseCheckFailures(t *testing.T) {
	for _, scenario := range []struct {
		name, message string
		err           error
	}{
		{"missing socket", "updater socket is missing", os.ErrNotExist},
		{"socket permissions", "ownership and permissions", os.ErrPermission},
		{"release check unavailable", "unavailable or its release check failed", nil},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			client := NewClient(t.TempDir(), "v1.0.0")
			client.checker.client = fixtureHTTP(t, func(*http.Request) (int, string) { return 200, `[{"tag_name":"v1.1.0"}]` })
			client.client.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
				if scenario.err != nil {
					return nil, &os.PathError{Op: "dial", Path: "/private/socket", Err: scenario.err}
				}
				return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("Release check unavailable."))}, nil
			})
			status, err := client.Status(context.Background())
			if err != nil || status.Managed || status.Available.Version != "v1.1.0" || !strings.Contains(status.Message, scenario.message) || strings.Contains(status.Message, "/private/socket") || strings.Contains(status.Message, "Start Piped with its integrated supervisor") {
				t.Fatal("updater failure was misreported or disclosed private details", status, err)
			}
		})
	}
}
