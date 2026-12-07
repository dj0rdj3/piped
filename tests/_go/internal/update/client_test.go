package update

import (
	"context"
	"io"
	"net/http"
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
