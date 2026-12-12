package response

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"piped/internal/problem"
)

func TestPublicDiagnosticsNeverExposeTheWrappedRuntimeFailure(t *testing.T) {
	var logs bytes.Buffer
	w := httptest.NewRecorder()
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	err := fmt.Errorf("private guest stack and secret: %w", problem.NewCoded(problem.Unavailable, "plugin_action_timeout", "plugin action failed or exceeded its limits"))
	WriteError(w, err, logger)
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 503 || w.Header().Get("Retry-After") != "2" || body["code"] != "plugin_action_timeout" {
		t.Fatal("missing retryable diagnostic", w.Code, body)
	}
	if strings.Contains(w.Body.String()+logs.String(), "private") || logs.Len() != 0 {
		t.Fatal("private runtime error was disclosed or unnecessarily logged")
	}
	for _, failure := range []error{problem.New(problem.Invalid, "invalid input"), problem.NewCoded(problem.Unavailable, "https://secret.test", "safe")} {
		w = httptest.NewRecorder()
		WriteError(w, failure, logger)
		body = nil
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if _, exists := body["code"]; exists {
			t.Fatal("uncoded or unsafe diagnostic leaked into response")
		}
	}
}
