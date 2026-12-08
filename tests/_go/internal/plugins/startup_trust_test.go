package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"piped/internal/store"
)

type failedStartupRepository struct {
	Repository
	loadFailure, trustFailure error
	inherited                 bool
}

func (repository *failedStartupRepository) LoadPluginConfigurations(context.Context) ([]store.PluginConfiguration, error) {
	return nil, repository.loadFailure
}
func (repository *failedStartupRepository) InheritPluginConnectionTrust(context.Context, string, map[string]bool) error {
	repository.inherited = true
	return repository.trustFailure
}

func TestPluginStartupCannotContinueAfterStoredConfigurationOrTrustFailure(t *testing.T) {
	original, db, _, _ := secretFixture(t, connectionTestManifest())
	sentinel := errors.New("fixture startup storage unavailable")
	for _, trust := range []bool{false, true} {
		repository := &failedStartupRepository{Repository: db}
		if trust {
			repository.trustFailure = sentinel
		} else {
			repository.loadFailure = sentinel
		}
		settings := original.config
		settings.Store = repository
		manager, err := New(context.Background(), settings)
		if manager != nil {
			manager.Close()
		}
		if !errors.Is(err, sentinel) || repository.inherited != trust {
			t.Fatal("startup acknowledged unavailable stored policy", trust, repository.inherited, err)
		}
	}
}

func TestDraftConnectionRejectsUndeclaredCertificatePolicy(t *testing.T) {
	manager, _, actor, _ := secretFixture(t, connectionTestManifest())
	for _, policy := range []map[string]bool{{"undeclared": true}, {"provider": false}} {
		if err := manager.TestConnectionDraft(context.Background(), actor, "fixture", 0, ConnectionChanges{VerifyCertificates: policy}); err == nil {
			t.Fatal("invalid certificate exception reached a guest", policy)
		}
	}
}

func TestOmittedSecretValuePreservesSavedCredentialAndReadsRecheckRevocation(t *testing.T) {
	manager, db, actor, _ := secretFixture(t, connectionTestManifest())
	secret := "original private token"
	if _, err := manager.SaveSecrets(context.Background(), actor, "fixture", 0, []SecretChange{{Name: "token", Value: &secret}}); err != nil {
		t.Fatal(err)
	}
	before, err := db.PluginSecret(context.Background(), actor, "fixture", "token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.SaveSecrets(context.Background(), actor, "fixture", 1, []SecretChange{{Name: "token"}}); err != nil {
		t.Fatal(err)
	}
	after, err := db.PluginSecret(context.Background(), actor, "fixture", "token")
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("omitted value changed saved credential", err)
	}
	if err := db.DeleteSession(context.Background(), actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	value, err := manager.readSecret(context.Background(), &invocation{entry: manager.entries[0], actor: actor}, json.RawMessage(`{"name":"token"}`))
	if !errors.Is(err, store.ErrUnauthorized) || len(value) != 0 {
		t.Fatal("revoked caller obtained a plugin credential", err)
	}
}
