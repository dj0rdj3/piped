package store

import (
	"bytes"
	"context"
	"errors"
	"testing"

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
	metadata, err = db.SavePluginSecrets(ctx, actor, "one", 0, []PluginSecretChange{{Name: "token", Ciphertext: value}})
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
	if _, err := db.SavePluginSecrets(ctx, actor, "one", 0, nil); !errors.Is(err, ErrPluginSecretsChanged) {
		t.Fatalf("stale update: %v", err)
	}
	metadata, err = db.SavePluginSecrets(ctx, actor, "one", 1, nil)
	if err != nil || len(metadata.Names) != 1 {
		t.Fatal("omitted changes lost secret", err)
	}
	metadata, err = db.SavePluginSecrets(ctx, actor, "one", 2, []PluginSecretChange{{Name: "token"}})
	if err != nil || len(metadata.Names) != 0 {
		t.Fatal("secret removal failed", err)
	}
	if err := db.DeleteSession(ctx, actor.SessionHash); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SavePluginSecrets(ctx, actor, "one", 3, nil); !errors.Is(err, ErrUnauthorized) {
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
