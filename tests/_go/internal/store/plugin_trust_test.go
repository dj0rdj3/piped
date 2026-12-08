package store

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func TestConnectionPolicySharesVersionAuthorityAndCiphertextSnapshot(t *testing.T) {
	ctx := context.Background()
	db := openTest(t)
	user, err := db.InitAdmin(ctx, "trust-admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	actor := actorFor(t, db, user, "trust-session")
	metadata, err := db.SavePluginConnection(ctx, actor, "fixture", 0, []PluginSecretChange{{Name: "token", Ciphertext: []byte("encrypted-old")}}, map[string]bool{"pve": false}, nil)
	if err != nil || metadata.Version != 1 || metadata.VerifyCertificates["pve"] {
		t.Fatal("connection save", err)
	}
	old, err := db.PluginConnectionSnapshot(ctx, actor, "fixture", 1)
	if err != nil || old.VerifyCertificates["pve"] || !bytes.Equal(old.Secrets["token"], []byte("encrypted-old")) {
		t.Fatal("connection snapshot", err)
	}
	if _, err := db.SavePluginConnection(ctx, actor, "fixture", 0, []PluginSecretChange{{Name: "token", Ciphertext: []byte("encrypted-stale")}}, map[string]bool{"pve": true}, nil); !errors.Is(err, ErrPluginSecretsChanged) {
		t.Fatal("stale policy accepted", err)
	}
	if _, err := db.SavePluginConnection(ctx, actor, "fixture", 1, []PluginSecretChange{{Name: "token", Ciphertext: []byte("encrypted-new")}}, map[string]bool{"pve": true}, nil); err != nil {
		t.Fatal(err)
	}
	if old.VerifyCertificates["pve"] || !bytes.Equal(old.Secrets["token"], []byte("encrypted-old")) {
		t.Fatal("admitted snapshot changed")
	}
	if _, err := db.PluginConnectionSnapshot(ctx, actor, "fixture", 1); !errors.Is(err, ErrPluginSecretsChanged) {
		t.Fatal("stale draft snapshot accepted", err)
	}
	current, err := db.PluginConnectionSnapshot(ctx, actor, "fixture", 2)
	if err != nil || !current.VerifyCertificates["pve"] || !bytes.Equal(current.Secrets["token"], []byte("encrypted-new")) {
		t.Fatal("mixed connection revision", err)
	}
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SavePluginConnection(ctx, actor, "fixture", 2, nil, map[string]bool{"pve": false}, nil); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("revoked policy write", err)
	}
	if _, err := db.PluginConnectionSnapshot(ctx, actor, "fixture", -1); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("revoked policy read", err)
	}
}

func TestLegacyConnectionPolicyIsInheritedOnlyOnceAndNewSettingsStaySafe(t *testing.T) {
	ctx := context.Background()
	db := openTest(t)
	if _, err := db.db.ExecContext(ctx, `INSERT INTO plugin_settings(plugin_id, version) VALUES('legacy', 4)`); err != nil {
		t.Fatal(err)
	}
	if err := db.InheritPluginConnectionTrust(ctx, "missing", map[string]bool{"pve": false}); err != nil {
		t.Fatal(err)
	}
	if err := db.InheritPluginConnectionTrust(ctx, "legacy", map[string]bool{"pve": false, "verified": true}); err != nil {
		t.Fatal(err)
	}
	if err := db.InheritPluginConnectionTrust(ctx, "legacy", map[string]bool{"pve": true}); err != nil {
		t.Fatal(err)
	}
	user, err := db.InitAdmin(ctx, "legacy-admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	actor := actorFor(t, db, user, "legacy-session")
	metadata, err := db.PluginSecretMetadata(ctx, actor, "legacy")
	if err != nil || metadata.Version != 4 || len(metadata.VerifyCertificates) != 2 || metadata.VerifyCertificates["pve"] || !metadata.VerifyCertificates["verified"] {
		t.Fatal("legacy policy changed", metadata, err)
	}
	if _, err := db.SavePluginSecrets(ctx, actor, "new", 0, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.InheritPluginConnectionTrust(ctx, "new", map[string]bool{"pve": false}); err != nil {
		t.Fatal(err)
	}
	fresh, err := db.PluginSecretMetadata(ctx, actor, "new")
	if err != nil || len(fresh.VerifyCertificates) != 0 {
		t.Fatal("new configuration inherited an exception", fresh, err)
	}
}

func TestStoredNullCertificatePolicyFailsClosedWithoutChangingConfiguration(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	user, err := db.InitAdmin(ctx, "trust-corruption", "hash")
	if err != nil {
		t.Fatal(err)
	}
	actor := actorFor(t, db, user, "trust-corruption-session")
	if _, err := db.SavePluginConnection(ctx, actor, "fixture", 0, nil, map[string]bool{"pve": true}, nil); err != nil {
		t.Fatal(err)
	}
	for _, policy := range []string{"null", `{"pve":null}`, `{"pve":"false"}`, `{"pve":0}`} {
		if _, err := db.db.ExecContext(ctx, "UPDATE plugin_connection_trust SET verification = ? WHERE plugin_id = 'fixture'", policy); err != nil {
			t.Fatal(err)
		}
		if snapshot, err := db.PluginConnectionSnapshot(ctx, actor, "fixture", 1); err == nil || len(snapshot.Secrets) != 0 || len(snapshot.VerifyCertificates) != 0 {
			t.Fatal("corrupt certificate policy became an exception", policy, err)
		}
		if _, err := db.SavePluginConnection(ctx, actor, "fixture", 1, nil, map[string]bool{"pve": false}, nil); err == nil {
			t.Fatal("corrupt configuration was silently rewritten")
		}
		var version int
		if err := db.db.QueryRowContext(ctx, "SELECT version FROM plugin_settings WHERE plugin_id = 'fixture'").Scan(&version); err != nil || version != 1 {
			t.Fatal("failed verification read changed its version", err)
		}
	}
}

func TestAbsentLegacyTrustReadsSafelyAndInheritanceFailureIsAtomic(t *testing.T) {
	ctx := context.Background()
	fixture := func(t *testing.T) atomicFixture {
		current := newAtomicFixture(t)
		if _, err := current.db.db.ExecContext(ctx, "INSERT INTO plugin_settings(plugin_id,version) VALUES('legacy',42)"); err != nil {
			t.Fatal(err)
		}
		return current
	}
	current := fixture(t)
	metadata, err := current.db.PluginSecretMetadata(ctx, current.actor, "legacy")
	if err != nil || metadata.Version != 42 || len(metadata.VerifyCertificates) != 0 {
		t.Fatal("missing legacy trust became a certificate exception", err)
	}
	checkStorageFaultCases(t, fixture, []atomicCase{{name: "inherit reviewed legacy policy", run: func(current atomicFixture) error {
		return current.db.InheritPluginConnectionTrust(ctx, "legacy", map[string]bool{"provider": false})
	}}})
	if err := current.db.InheritPluginConnectionTrust(ctx, "legacy", map[string]bool{"provider": false}); err != nil {
		t.Fatal(err)
	}
	inherited, err := current.db.PluginSecretMetadata(ctx, current.actor, "legacy")
	value, present := inherited.VerifyCertificates["provider"]
	if err != nil || inherited.Version != 42 || !present || value {
		t.Fatal("explicit legacy policy or its version changed", err)
	}
}
