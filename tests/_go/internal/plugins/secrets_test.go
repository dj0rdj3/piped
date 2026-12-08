package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"piped/internal/access"
	"strings"
	"testing"
	"time"

	"piped/internal/auth"
	"piped/internal/secrets"
	"piped/internal/store"
)

func secretFixture(t *testing.T, mft Manifest) (*Manager, *store.Store, store.Actor, *secrets.Vault) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "data", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	user, err := db.InitAdmin(ctx, "plugin-owner", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSession(ctx, user, "plugin-session", time.Now().Unix(), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	actor := access.Authenticated(user, access.SessionIdentity{Hash: "plugin-session"})
	vault, _ := secrets.New(bytes.Repeat([]byte{39}, 32))
	m := fixtureManager(t, mft, guest(t), Config{Store: db, Vault: vault, Authorize: db.Authorize, DataDirectory: filepath.Join(t.TempDir(), "files")})
	return m, db, actor, vault
}

func TestSecretSDKRequiresDeclaredGrantAndCallerScope(t *testing.T) {
	for _, grant := range []bool{false, true} {
		mft := manifest()
		mft.Actions = append(mft.Actions, "secret")
		if grant {
			mft.Capabilities = []string{"secrets:read"}
			mft.Secrets = []string{"token"}
		}
		m, db, actor, vault := secretFixture(t, mft)
		ctx := context.Background()
		ciphertext := vault.Seal(secretPurpose("fixture", "token"), []byte("fixture-private-token"))
		if _, err := db.SavePluginSecrets(ctx, actor, "fixture", 0, []store.PluginSecretChange{{Name: "token", Ciphertext: ciphertext}}, nil); err != nil {
			t.Fatal(err)
		}
		for _, scoped := range []bool{false, true} {
			scopes := []string{store.ScopePluginsInvoke}
			if scoped {
				scopes = append(scopes, store.ScopePluginsSecrets)
			}
			key, raw, err := auth.NewUserAPIKey(actor.User, fmt.Sprint("fixture-", grant, scoped), scopes, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			hash := auth.TokenHash(raw)
			if err := db.CreateUserAPIKey(ctx, actor, key, hash); err != nil {
				t.Fatal(err)
			}
			caller, err := db.ResolveAPIKey(ctx, hash, time.Now().Unix())
			if err != nil {
				t.Fatal(err)
			}
			result, err := m.Invoke(ctx, caller, "fixture", "secret", json.RawMessage(`{"name":"token"}`))
			allowed := scoped && grant
			if err != nil || string(result.Data["matches"]) != fmt.Sprint(allowed) || string(result.Data["denied"]) != fmt.Sprint(!allowed) {
				t.Fatalf("grant=%v scope=%v: %+v %v", grant, scoped, result, err)
			}
			for _, name := range []string{"undeclared", "../other/token", "PIPED_ENCRYPTION_KEY"} {
				input, _ := json.Marshal(map[string]string{"name": name})
				result, err := m.Invoke(ctx, caller, "fixture", "secret", input)
				if err != nil || string(result.Data["denied"]) != "true" {
					t.Fatalf("undeclared secret exposed: %v %+v", err, result)
				}
			}
		}
		public, err := m.SecretMetadata(ctx, actor, "fixture")
		encoded, _ := json.Marshal(public)
		if err != nil || bytes.Contains(encoded, []byte("fixture-private-token")) {
			t.Fatal("secret in metadata", err)
		}
	}
}

func TestSecretConfigurationValidationAndRevocation(t *testing.T) {
	mft := manifest()
	mft.Secrets = []string{"token"}
	mft.Capabilities = []string{"secrets:read"}
	m, db, actor, vault := secretFixture(t, mft)
	ctx := context.Background()
	for _, value := range []string{"", strings.Repeat("x", 4097), "has\x00nul", string([]byte{255})} {
		if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "token", Value: &value}}); err == nil {
			t.Fatal("invalid secret accepted")
		}
	}
	value := "fixture-private-token"
	for _, changes := range [][]SecretChange{
		{{Name: "unknown", Value: &value}}, {{Name: "token", Value: &value, Remove: true}}, {{Name: "token", Value: &value}, {Name: "token", Value: &value}},
	} {
		if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, changes); err == nil {
			t.Fatal("invalid secret changes accepted")
		}
	}
	metadata, err := m.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "token", Value: &value}})
	if err != nil || metadata.Version != 1 {
		t.Fatal("save", err)
	}
	ciphertext, err := db.PluginSecret(ctx, actor, "fixture", "token")
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := vault.Open(secretPurpose("fixture", "token"), ciphertext)
	if err != nil || string(plaintext) != value {
		t.Fatal("encryption", err)
	}
	clear(plaintext)
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, nil); !errors.Is(err, store.ErrPluginSecretsChanged) {
		t.Fatal("version", err)
	}
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 1, nil); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("revocation", err)
	}
}

func TestSecretDeclarationUpdateCanAtomicallyReplaceRetiredSlots(t *testing.T) {
	mft := manifest()
	mft.Capabilities = []string{"secrets:read"}
	for i := range 16 {
		mft.Secrets = append(mft.Secrets, fmt.Sprintf("new-%d", i))
	}
	m, db, actor, vault := secretFixture(t, mft)
	ctx := context.Background()
	previous := []store.PluginSecretChange{}
	changes := []SecretChange{}
	value := "replacement-token"
	for i, name := range mft.Secrets {
		retired := fmt.Sprintf("old-%d", i)
		previous = append(previous, store.PluginSecretChange{Name: retired, Ciphertext: vault.Seal(secretPurpose("fixture", retired), []byte("previous"))})
		changes = append(changes, SecretChange{Name: retired, Remove: true}, SecretChange{Name: name, Value: &value})
	}
	if _, err := db.SavePluginSecrets(ctx, actor, "fixture", 0, previous, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 1, []SecretChange{{Name: "new-0", Value: &value}}); err == nil {
		t.Fatal("aggregate secret limit bypassed")
	}
	metadata, err := m.SecretMetadata(ctx, actor, "fixture")
	if err != nil || metadata.Version != 1 || len(metadata.Names) != 16 {
		t.Fatalf("rejected update changed state: %+v %v", metadata, err)
	}
	metadata, err = m.SaveSecrets(ctx, actor, "fixture", 1, changes)
	if err != nil || metadata.Version != 2 || len(metadata.Names) != 16 {
		t.Fatalf("retired replacement: %+v %v", metadata, err)
	}
	for _, name := range metadata.Names {
		if !strings.HasPrefix(name, "new-") {
			t.Fatal("retired slot remained")
		}
	}
}

func TestSecretSDKHonorsConfiguredAuthorizationPolicy(t *testing.T) {
	mft := manifest()
	mft.Actions = append(mft.Actions, "secret")
	mft.Secrets = []string{"token"}
	mft.Capabilities = []string{"secrets:read"}
	m, _, actor, _ := secretFixture(t, mft)
	value := "fixture-private-token"
	if _, err := m.SaveSecrets(context.Background(), actor, "fixture", 0, []SecretChange{{Name: "token", Value: &value}}); err != nil {
		t.Fatal(err)
	}
	authorize := m.config.Authorize
	m.config.Authorize = func(ctx context.Context, actor store.Actor, scope string) error {
		if scope == store.ScopePluginsSecrets {
			return store.ErrForbidden
		}
		return authorize(ctx, actor, scope)
	}
	result, err := m.Invoke(context.Background(), actor, "fixture", "secret", json.RawMessage(`{"name":"token"}`))
	if err != nil || string(result.Data["denied"]) != "true" {
		t.Fatalf("configured secret policy bypassed: %+v %v", result, err)
	}
}

func TestSecretControlsRejectUnavailablePluginsAndMalformedChanges(t *testing.T) {
	mft := manifest()
	mft.Capabilities = []string{"secrets:read"}
	mft.Secrets = []string{"token"}
	m, _, actor, _ := secretFixture(t, mft)
	ctx := context.Background()
	if _, err := m.SecretMetadata(ctx, actor, "missing-plugin"); err == nil {
		t.Fatal("missing plugin secret metadata exposed")
	}
	if _, err := m.SaveSecrets(ctx, actor, "fixture", -1, nil); err == nil {
		t.Fatal("negative version accepted")
	}
	changes := make([]SecretChange, 33)
	for i := range changes {
		changes[i] = SecretChange{Name: fmt.Sprintf("retired-%d", i), Remove: true}
	}
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, changes); err == nil {
		t.Fatal("oversized otherwise valid change batch accepted")
	}
	call := &invocation{actor: actor, entry: m.entries[0]}
	if _, err := m.readSecret(ctx, call, json.RawMessage(`{"name":false}`)); err == nil {
		t.Fatal("malformed secret name accepted")
	}
	metadata, err := m.SecretMetadata(ctx, actor, "fixture")
	if err != nil || metadata.Version != 0 || len(metadata.Names) != 0 {
		t.Fatal("rejected changes modified secrets", metadata, err)
	}
}

func TestInvokeRejectsMalformedInputAndRevokedAuthorityBeforeExecution(t *testing.T) {
	mft := manifest()
	mft.Capabilities = []string{"secrets:read"}
	mft.Secrets = []string{"token"}
	m, db, actor, _ := secretFixture(t, mft)
	ctx := context.Background()
	for _, input := range []json.RawMessage{nil, []byte(`[]`), []byte(`null`), []byte(`{"broken"`), []byte(`{"value":"` + strings.Repeat("x", 65536) + `"}`)} {
		if _, err := m.Invoke(ctx, actor, "fixture", "echo", input); err == nil {
			t.Fatal("invalid action payload accepted")
		}
	}
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Invoke(ctx, actor, "fixture", "echo", json.RawMessage(`{}`)); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("revoked authority invoked backend", err)
	}
}
