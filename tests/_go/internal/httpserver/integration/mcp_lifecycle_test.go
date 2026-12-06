//go:build development

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"piped/internal/store"
)

func mcpSession(t *testing.T, h *harness, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "lifecycle-contract-test", Version: "1.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.origin + "/mcp", HTTPClient: &http.Client{Transport: handlerTransport{handler: h.handler, token: token}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func callLifecycleTool(t *testing.T, session *mcp.ClientSession, name string, args any, failed bool) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || result == nil || result.IsError != failed {
		t.Fatalf("%s: failed=%v result=%+v err=%v", name, failed, result, err)
	}
	if len(result.Content) != 1 {
		t.Fatalf("%s returned no singular public result", name)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("%s returned unexpected content", name)
	}
	for _, private := range []string{"initial-fixture-password", "replacement-fixture-password", "$argon2id$", "encrypted_secret", "password_hash"} {
		if strings.Contains(text.Text, private) {
			t.Fatalf("%s disclosed private material", name)
		}
	}
	return []byte(text.Text)
}

func TestMCPAccountMutationsEnforceIdentityAndChangeRealAuthentication(t *testing.T) {
	h := newHarness(t, false, true)
	key, token := h.issueKey(t, store.ScopeUsersRead, store.ScopeUsersWrite)
	session := mcpSession(t, h, token)
	body := callLifecycleTool(t, session, "create_user", map[string]any{"username": "mcp-fixture", "password": "initial-fixture-password"}, false)
	var user store.User
	if err := json.Unmarshal(body, &user); err != nil || user.ID == 0 || user.Username != "mcp-fixture" {
		t.Fatal("created account was changed", err)
	}
	old := h.login(t, "mcp-fixture", "initial-fixture-password")
	callLifecycleTool(t, session, "change_user_password", map[string]any{"id": user.ID, "password": "replacement-fixture-password"}, false)
	expect(t, h.request("GET", "/api/auth/me", nil, old), 401)
	expect(t, h.request("POST", "/api/auth/login", map[string]string{"username": "mcp-fixture", "password": "initial-fixture-password"}, nil), 401)
	current := h.login(t, "mcp-fixture", "replacement-fixture-password")
	for _, id := range []int64{0, -1} {
		callLifecycleTool(t, session, "change_user_password", map[string]any{"id": id, "password": "replacement-fixture-password"}, true)
		callLifecycleTool(t, session, "delete_user", map[string]any{"id": id}, true)
	}
	callLifecycleTool(t, session, "delete_user", map[string]any{"id": key.UserID}, true)
	callLifecycleTool(t, session, "delete_user", map[string]any{"id": user.ID}, false)
	expect(t, h.request("GET", "/api/auth/me", nil, current), 401)
	expect(t, h.request("POST", "/api/auth/login", map[string]string{"username": "mcp-fixture", "password": "replacement-fixture-password"}, nil), 401)
	body = callLifecycleTool(t, session, "list_users", map[string]any{}, false)
	var listed struct {
		Users []store.User `json:"users"`
	}
	if err := json.Unmarshal(body, &listed); err != nil || len(listed.Users) != 1 || listed.Users[0].Username != "admin" {
		t.Fatal("MCP account changes affected the wrong administrator", err)
	}
}

func TestMCPControlsCannotModifyOrReexecuteCompletedHistory(t *testing.T) {
	h := newHarness(t, false, true)
	cookie := h.login(t, "admin", testPassword)
	host := responseHost(t, h.request("POST", "/api/hosts", hostBody(), cookie))
	job := responseJob(t, h.request("POST", "/api/jobs", jobBody(host.ID), cookie))
	ctx := context.Background()
	actor, err := h.auth.Resolve(ctx, cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	admission, err := h.store.AdmitRun(ctx, actor, store.RunAdmission{ID: "completed-mcp-fixture", RequestID: "completed-mcp-fixture", JobID: job.ID, Version: job.Version})
	if err != nil {
		t.Fatal(err)
	}
	run := admission.PublicRun()
	if err := h.store.SetRunHost(ctx, run.ID, host.ID, "succeeded", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := h.store.FinishRun(ctx, run.ID, "succeeded"); err != nil {
		t.Fatal(err)
	}
	before, err := h.store.Run(ctx, actor, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, token := h.issueKey(t, store.ScopeRunsRead, store.ScopeRunsWrite, store.ScopeHostsWrite)
	session := mcpSession(t, h, token)
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"list_runs", map[string]any{"job_id": job.ID}},
		{"get_run", map[string]any{"run_id": run.ID}},
	} {
		body := callLifecycleTool(t, session, tc.name, tc.args, false)
		if !strings.Contains(string(body), run.ID) || !strings.Contains(string(body), "succeeded") {
			t.Fatal("MCP lost completed history")
		}
	}
	status := callLifecycleTool(t, session, "get_runtime_status", map[string]any{}, false)
	var runtime struct {
		Ready      bool `json:"ready"`
		ActiveRuns int  `json:"active_runs"`
	}
	if err := json.Unmarshal(status, &runtime); err != nil || !runtime.Ready || runtime.ActiveRuns != 0 {
		t.Fatal("completed fixture appeared active", err)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"send_run_input", map[string]any{"run_id": run.ID, "host_id": host.ID, "data": "must-not-be-sent\n"}},
		{"cancel_run_host", map[string]any{"run_id": run.ID, "host_id": host.ID}},
		{"approve_run_host_key", map[string]any{"run_id": run.ID, "host_id": host.ID, "fingerprint": "SHA256:untrusted", "accept": true}},
	} {
		callLifecycleTool(t, session, tc.name, tc.args, true)
	}
	after, err := h.store.Run(ctx, actor, run.ID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("terminal control changed completed history", err)
	}
	runs, err := h.store.Runs(ctx, actor, job.ID)
	if err != nil || len(runs) != 1 {
		t.Fatal("terminal control replayed execution", err)
	}
	chunks, err := h.store.RunOutput(ctx, actor, run.ID, host.ID, 0)
	if err != nil || len(chunks) != 0 {
		t.Fatal("terminal control produced output for completed history", err)
	}
	expect(t, h.bearerRequest("DELETE", "/api/development/v1/runs/"+run.ID, token, nil, nil), 204)
	expect(t, h.bearerRequest("DELETE", "/api/development/v1/runs/"+run.ID, token, nil, nil), 404)
	if _, err := h.store.Run(ctx, actor, run.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("development cleanup retained deleted history", err)
	}

}

func TestMCPCredentialAndNotificationMutationsChangeOnlySelectedResources(t *testing.T) {
	h := newHarness(t, false, true)
	_, token := h.issueKey(t, store.ScopeCredentialsRead, store.ScopeCredentialsWrite, store.ScopeNotificationsRead, store.ScopeNotificationsWrite)
	session := mcpSession(t, h, token)
	encoded := callLifecycleTool(t, session, "create_credential", map[string]any{"mode": "generate", "name": "Lifecycle key"}, false)
	var credential struct {
		ID        string `json:"id"`
		PublicKey string `json:"public_key"`
	}
	if err := json.Unmarshal(encoded, &credential); err != nil || credential.ID == "" || credential.PublicKey == "" {
		t.Fatal("credential creation lost public identity", err)
	}
	callLifecycleTool(t, session, "rename_credential", map[string]any{"id": credential.ID, "name": "Renamed lifecycle key"}, false)
	encoded = callLifecycleTool(t, session, "list_credentials", map[string]any{}, false)
	var listed struct {
		Credentials []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			PublicKey string `json:"public_key"`
		} `json:"credentials"`
	}
	if err := json.Unmarshal(encoded, &listed); err != nil || len(listed.Credentials) != 1 || listed.Credentials[0].ID != credential.ID || listed.Credentials[0].Name != "Renamed lifecycle key" || listed.Credentials[0].PublicKey != credential.PublicKey {
		t.Fatal("credential rename changed key material or wrong resource", err)
	}
	callLifecycleTool(t, session, "delete_credential", map[string]any{"id": credential.ID}, false)
	encoded = callLifecycleTool(t, session, "list_credentials", map[string]any{}, false)
	if err := json.Unmarshal(encoded, &listed); err != nil || len(listed.Credentials) != 0 {
		t.Fatal("deleted credential remained accessible", err)
	}
	encoded = callLifecycleTool(t, session, "save_notification_target", map[string]any{"settings": map[string]any{"type": "webhook", "name": "Lifecycle hook", "method": "POST", "content_type": "text/plain", "body": "$job", "enabled": true, "default_enabled": false, "version": 0, "endpoint": map[string]any{"url": "https://example.invalid/hook"}}}, false)
	var saved struct {
		Target store.NotificationTarget `json:"target"`
	}
	if err := json.Unmarshal(encoded, &saved); err != nil || saved.Target.ID == "" || saved.Target.Version != 1 {
		t.Fatal("notification creation lost identity", err)
	}
	callLifecycleTool(t, session, "delete_notification_target", map[string]any{"id": saved.Target.ID, "version": saved.Target.Version}, false)
	encoded = callLifecycleTool(t, session, "list_notification_targets", map[string]any{}, false)
	var targets struct {
		Targets []store.NotificationTarget `json:"targets"`
	}
	if err := json.Unmarshal(encoded, &targets); err != nil || len(targets.Targets) != 0 {
		t.Fatal("deleted webhook remained accessible", err)
	}
}

func TestMCPHostDeletionCascadesWithoutGrantingJobWriteAuthority(t *testing.T) {
	h := newHarness(t, false, true)
	cookie := h.login(t, "admin", testPassword)
	host := responseHost(t, h.request("POST", "/api/hosts", hostBody(), cookie))
	input := jobBody(host.ID)
	input["schedule"] = map[string]any{"cron": "* * * * *", "enabled": true}
	job := responseJob(t, h.request("POST", "/api/jobs", input, cookie))
	_, token := h.issueKey(t, store.ScopeHostsWrite, store.ScopeJobsRead)
	session := mcpSession(t, h, token)
	// Discovery is scoped: this actor can delete hosts but cannot rewrite scripts.
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "save_job" {
			t.Fatal("host deletion granted arbitrary job writes")
		}
	}
	callLifecycleTool(t, session, "delete_host", map[string]any{"id": host.ID, "version": host.Version}, false)
	encoded := callLifecycleTool(t, session, "list_jobs", map[string]any{}, false)
	var result struct {
		Jobs []store.Job `json:"jobs"`
	}
	if err := json.Unmarshal(encoded, &result); err != nil || len(result.Jobs) != 1 || result.Jobs[0].ID != job.ID || result.Jobs[0].Version != 2 || len(result.Jobs[0].HostIDs) != 0 || result.Jobs[0].Schedule.Enabled {
		t.Fatal("MCP returned stale targets or schedule", string(encoded), err)
	}
}
