package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"piped/internal/problem"
	"piped/internal/store"
)

func TestRuntimeFailureDiagnosticsDistinguishLimitsWithoutDisclosingGuestErrors(t *testing.T) {
	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })
	m := fixtureManager(t, manifest(), guest(t), Config{})
	for _, tc := range []struct{ action, code string }{
		{"malformed", "plugin_protocol_error"}, {"flood", "plugin_output_limit"}, {"error", "plugin_runtime_error"},
		{"loop", "plugin_action_timeout"}, {"loop", "plugin_action_cancelled"},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		if tc.code == "plugin_action_timeout" {
			cancel()
			ctx, cancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
		}
		if tc.code == "plugin_action_cancelled" {
			cancel()
		}
		_, err := m.Invoke(ctx, store.Actor{}, "fixture", tc.action, json.RawMessage(`{"secret":"PRIVATE_ACTION_INPUT","filename":"PRIVATE_PLUGIN_FILE"}`))
		cancel()
		var failure *problem.Error
		if !errors.As(err, &failure) || failure.Code() != tc.code {
			t.Fatalf("%s: wrong failure classification: %v", tc.action, err)
		}
		if strings.Contains(err.Error(), "private runtime diagnostics") {
			t.Fatal("guest diagnostics escaped")
		}
	}
	if logs.Len() > 8192 || strings.Contains(logs.String(), "PRIVATE_") || strings.Contains(logs.String(), "private runtime diagnostics") {
		t.Fatal("plugin diagnostics leaked guest data or exceeded the bounded failure count")
	}
	records := bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte{'\n'})
	if len(records) != 5 {
		t.Fatal("expected one sanitized record for each failed action", len(records))
	}
	for _, record := range records {
		var fields map[string]any
		if err := json.Unmarshal(record, &fields); err != nil {
			t.Fatal(err)
		}
		if len(fields) != 8 || fields["plugin"] != "fixture" || fields["level"] != "WARN" || fields["msg"] != "plugin execution stopped" || fields["file_bytes"] != float64(0) {
			t.Fatal("diagnostic record changed its public field whitelist", fields)
		}
		for _, name := range []string{"time", "action", "code"} {
			if value, ok := fields[name].(string); !ok || value == "" {
				t.Fatal("missing fixed diagnostic field", name)
			}
		}
		if duration, ok := fields["duration_ms"].(float64); !ok || duration < 0 {
			t.Fatal("diagnostic duration is invalid")
		}
	}
}
