package store

import (
	"bytes"
	"context"
	"errors"
	"piped/tests/testidentity"
	"strings"
	"testing"
	"time"

	"piped/internal/secrets"
)

func TestPluginSecretsAreEncryptedIsolatedVersionedAndAuthorized(t *testing.T) {
	ctx := context.Background()
	db := openTest(t)
	vault, _ := secrets.New(bytes.Repeat([]byte{37}, 32))
	if err := db.VerifyVault(ctx, vault); err != nil {
		t.Fatal(err)
	}
	user, err := db.InitAdmin(ctx, "plugin-owner", "hash")
	if err != nil {
		t.Fatal(err)
	}
	actor := actorFor(t, db, user, "plugin-session")
	metadata, err := db.PluginSecretMetadata(ctx, actor, "one")
	if err != nil || metadata.Version != 0 || len(metadata.Names) != 0 {
		t.Fatalf("initial: %+v %v", metadata, err)
	}
	value := vault.Seal("plugin:one:secret:token", []byte("private-value"))
	metadata, err = db.SavePluginSecrets(ctx, actor, "one", 0, []PluginSecretChange{{Name: "token", Ciphertext: value}}, nil)
	if err != nil || metadata.Version != 1 || len(metadata.Names) != 1 {
		t.Fatalf("save: %+v %v", metadata, err)
	}
	ciphertext, err := db.PluginSecret(ctx, actor, "one", "token")
	if err != nil || bytes.Contains(ciphertext, []byte("private-value")) {
		t.Fatalf("ciphertext: %v", err)
	}
	for _, purpose := range []string{"plugin:two:secret:token", "plugin:one:secret:other"} {
		if _, err := vault.Open(purpose, ciphertext); !errors.Is(err, secrets.ErrDecrypt) {
			t.Fatal("ciphertext binding lost")
		}
	}
	if _, err := db.PluginSecret(ctx, actor, "two", "token"); err == nil {
		t.Fatal("cross-plugin secret access")
	}
	if _, err := db.SavePluginSecrets(ctx, actor, "one", 0, nil, nil); !errors.Is(err, ErrPluginSecretsChanged) {
		t.Fatalf("stale update: %v", err)
	}
	metadata, err = db.SavePluginSecrets(ctx, actor, "one", 1, nil, nil)
	if err != nil || len(metadata.Names) != 1 {
		t.Fatal("omitted changes lost secret", err)
	}
	metadata, err = db.SavePluginSecrets(ctx, actor, "one", 2, []PluginSecretChange{{Name: "token"}}, nil)
	if err != nil || len(metadata.Names) != 0 {
		t.Fatal("secret removal failed", err)
	}
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SavePluginSecrets(ctx, actor, "one", 3, nil, nil); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked save: %v", err)
	}
	if _, err := db.PluginSecret(ctx, actor, "one", "token"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked read: %v", err)
	}
}

func TestMissingVaultVerificationRejectsPluginOnlySecrets(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	vault, _ := secrets.New(bytes.Repeat([]byte{38}, 32))
	if _, err := db.db.ExecContext(ctx, `INSERT INTO plugin_settings(plugin_id, version) VALUES('fixture', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `INSERT INTO plugin_secrets(plugin_id, name, encrypted_value) VALUES('fixture', 'token', ?)`, vault.Seal("plugin:fixture:secret:token", []byte("value"))); err != nil {
		t.Fatal(err)
	}
	if err := db.VerifyVault(ctx, vault); !errors.Is(err, secrets.ErrDecrypt) {
		t.Fatalf("missing verification accepted: %v", err)
	}
}

func TestConnectionSnapshotsAreVersionedAuthorizedCiphertextCopies(t *testing.T) {
	ctx := context.Background()
	db := openTest(t)
	user, err := db.InitAdmin(ctx, "snapshot-owner", "hash")
	if err != nil {
		t.Fatal(err)
	}
	actor := actorFor(t, db, user, "snapshot-session")
	values, err := db.PluginSecretsSnapshot(ctx, actor, "fixture", 0)
	if err != nil || values == nil || len(values) != 0 {
		t.Fatal("empty snapshot", values, err)
	}
	if _, err := db.SavePluginSecrets(ctx, actor, "fixture", 0, []PluginSecretChange{{Name: "token", Ciphertext: []byte("sealed-token")}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PluginSecretsSnapshot(ctx, actor, "fixture", 0); !errors.Is(err, ErrPluginSecretsChanged) {
		t.Fatal("stale snapshot accepted", err)
	}
	values, err = db.PluginSecretsSnapshot(ctx, actor, "fixture", 1)
	if err != nil || string(values["token"]) != "sealed-token" {
		t.Fatal("snapshot", values, err)
	}
	current, err := db.PluginSecretsSnapshot(ctx, actor, "fixture", -1)
	if err != nil || string(current["token"]) != "sealed-token" {
		t.Fatal("current broker snapshot failed", current, err)
	}
	clear(values["token"])
	stored, err := db.PluginSecret(ctx, actor, "fixture", "token")
	if err != nil || string(stored) != "sealed-token" {
		t.Fatal("snapshot mutation changed stored ciphertext", err)
	}
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PluginSecretsSnapshot(ctx, actor, "fixture", 1); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("revoked snapshot accepted", err)
	}
}

func TestPluginSecretWritesRecheckCurrentDelegatedScopes(t *testing.T) {
	db, owner := integrationFixture(t)
	ctx := context.Background()
	required := []string{ScopePluginsInvoke, ScopeHostsWrite, ScopePluginsSecrets}
	all := append([]string{ScopePluginsWrite}, required...)
	key := APIKey{ID: "delegated-secrets", UserID: owner.ID, Name: "Delegated secrets", Scopes: all, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := CreateLocalAPIKey(ctx, db, testidentity.Account(t, db, owner.User), key, "delegated-secrets-hash"); err != nil {
		t.Fatal(err)
	}
	caller, err := db.ResolveAPIKey(ctx, "delegated-secrets-hash", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	changes := []PluginSecretChange{{Name: "token", Ciphertext: []byte("encrypted-replacement")}}
	for _, revoked := range required {
		remaining := []string{ScopePluginsWrite}
		for _, scope := range required {
			if scope != revoked {
				remaining = append(remaining, scope)
			}
		}
		if _, err := db.db.ExecContext(ctx, `UPDATE api_keys SET scopes = ? WHERE id = ?`, strings.Join(remaining, ","), key.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.SavePluginSecrets(ctx, caller, "fixture", 0, changes, required); !errors.Is(err, ErrForbidden) {
			t.Fatal("stale delegated authority accepted", revoked, err)
		}
		metadata, err := db.PluginSecretMetadata(ctx, owner, "fixture")
		if err != nil || metadata.Version != 0 || len(metadata.Names) != 0 {
			t.Fatal("failed scope check partially saved secrets", metadata, err)
		}
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE api_keys SET scopes = ? WHERE id = ?`, strings.Join(all, ","), key.ID); err != nil {
		t.Fatal(err)
	}
	if metadata, err := db.SavePluginSecrets(ctx, caller, "fixture", 0, changes, required); err != nil || metadata.Version != 1 {
		t.Fatal("current delegated rights rejected", metadata, err)
	}
}
