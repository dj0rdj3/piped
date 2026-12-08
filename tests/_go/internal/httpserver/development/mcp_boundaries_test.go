//go:build development

package development

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"piped/internal/access"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"piped/internal/auth"
	"piped/internal/store"
)

func TestMCPOptionalServicesAreAbsentAndRetainedToolsRecheckAuthority(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "data", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	user, err := db.InitAdmin(ctx, "admin", "fixture-hash")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSession(ctx, user, "fixture-session", time.Now().Unix(), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	actor := access.Authenticated(user, access.SessionIdentity{Hash: "fixture-session"})
	actor.Scopes = []string{store.ScopeUsersRead, store.ScopeHostsRead, store.ScopeJobsRead, store.ScopeCredentialsRead, store.ScopeNotificationsRead, store.ScopeRunsRead}
	var logs bytes.Buffer
	service := &server{config: Config{Auth: &auth.Service{Store: db}, Logger: slog.New(slog.NewTextHandler(&logs, nil))}}
	transport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := service.newMCPServer(actor).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "optional-services-contract", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil || len(listed.Tools) != 1 || listed.Tools[0].Name != "list_users" {
		t.Fatal("unavailable services exposed callable capabilities", listed, err)
	}
	if err := db.DeleteSession(ctx, "fixture-session"); err != nil {
		t.Fatal(err)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_users", Arguments: map[string]any{}})
	if err != nil || result == nil || !result.IsError {
		t.Fatal("retained MCP tool bypassed current authority", result, err)
	}
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok && strings.Contains(text.Text, "fixture-hash") {
			t.Fatal("revoked tool disclosed private state")
		}
	}
	if got := service.mcpError(errors.New("private-driver-fixture")); got.Error() != "request failed; try again" || !strings.Contains(logs.String(), "private-driver-fixture") {
		t.Fatal("MCP private failure was exposed or lost from server diagnostics", got)
	}
}
