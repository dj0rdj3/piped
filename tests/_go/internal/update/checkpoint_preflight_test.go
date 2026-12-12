package update

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestNativeCheckpointPreflightFailurePreservesRunningProcessAndCannotStageOrDownload(t *testing.T) {
	n := nativeFixture(t)
	stageFixture(t, n, "v1.0.1", strings.Repeat("a", 64))
	ctx := preparedFixtureContext(t, context.Background(), n, "v1.0.1")
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(n.binary)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	n.checkpointRunner = func(_ context.Context, binary string, arguments ...string) ([]byte, error) {
		called = true
		if binary != n.binary || !reflect.DeepEqual(arguments, []string{"--action", "preflight"}) {
			t.Fatal("preflight did not use the running executable's read-only inspection", binary, arguments)
		}
		return nil, errors.New("PRIVATE_PREFLIGHT_STORAGE_FAILURE")
	}
	n.download.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		t.Error("failed storage preflight downloaded a candidate")
		return nil, errors.New("unexpected download")
	})
	err = n.Prepare(ctx, Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)})
	if err == nil || !called || strings.Contains(err.Error(), "PRIVATE_") {
		t.Fatal("failed preflight was accepted or disclosed raw details", err)
	}
	select {
	case <-n.done:
		t.Fatal("failed preflight stopped the existing application")
	default:
	}
	for _, name := range []string{n.staged, n.pending, n.previous} {
		if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("failed preflight published replacement authority", name, err)
		}
	}
	actual, err := os.ReadFile(n.binary)
	if err != nil || string(actual) != string(original) {
		t.Fatal("failed preflight changed the installed executable", err)
	}
}

func TestDockerCheckpointPreflightFailureCannotDownloadStopOrReplaceTheDeployment(t *testing.T) {
	d, engine := companionFixture(t)
	original := d.client.Transport
	inspected := false
	d.client.Transport = transportFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodGet && strings.HasPrefix(request.URL.Path, "/v1.57/exec/") && strings.HasSuffix(request.URL.Path, "/json") {
			inspected = true
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ContainerID":"` + oldContainerID + `","Running":false,"ExitCode":1}`)), Request: request}, nil
		}
		return original.RoundTrip(request)
	})
	err := d.Prepare(preparedFixtureContext(t, context.Background(), d, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)})
	if err == nil || !inspected || !strings.Contains(err.Error(), "storage preflight failed") {
		t.Fatal("failed application preflight was ignored", err)
	}
	for _, call := range engine.calls {
		if strings.Contains(call, "/stop") || strings.Contains(call, "/rename") || strings.Contains(call, "/images/create") || strings.Contains(call, "/containers/create") {
			t.Fatal("failed preflight disturbed or downloaded a replacement", call)
		}
	}
	old, found := engine.current(oldContainerID)
	if !found || !old.State.Running || old.Name != "/piped" {
		t.Fatal("failed preflight disturbed the running deployment")
	}
	if _, err := os.Stat(d.pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed preflight published replacement authority", err)
	}
}
