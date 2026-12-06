package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"piped/internal/store"
)

func previewManifest() Manifest {
	value := manifest()
	value.Actions = append(value.Actions, "preview-options")
	value.Views[0].Components = []Component{{ID: "options", Type: "form", Label: "Save and sync", CleanLabel: "Sync", Action: "echo", AfterAction: "inspect", PreviewAction: "preview-options", Fields: []Field{{ID: "value", Type: "text", Label: "Value"}}}}
	return value
}

func TestPublicPreviewHasNoWriteCapabilitiesAndPreservesDraftInput(t *testing.T) {
	value := previewManifest()
	value.Secrets = []string{"token"}
	value.Capabilities = []string{"secrets:read"}
	// Add real grants and storage after fixture creation, so denied writes cannot
	// be explained by absent capabilities or disabled storage.
	m, _, actor, _ := secretFixture(t, value)
	m.entries[0].Manifest.Capabilities = []string{"storage:read", "storage:write", "hosts:write", "secrets:read", "schedule:write", "notifications:send"}
	m.config.DataDirectory = filepath.Join(t.TempDir(), "files")
	if err := m.openStorage(m.entries[0]); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	secretValue := "assigned-private-token"
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "token", Value: &secretValue}}); err != nil {
		t.Fatal(err)
	}
	writesDispatched := 0
	m.config.Dispatch = func(context.Context, store.Actor, string, json.RawMessage) (any, error) {
		writesDispatched++
		return nil, nil
	}
	result, err := m.Preview(ctx, actor, "fixture", "preview-options", json.RawMessage(`{"value":"draft"}`), 0, nil)
	if err != nil || result.Error != "" || string(result.Data["settings"]) != `{"value":"draft"}` {
		t.Fatal("public preview failed", result, err)
	}
	if writesDispatched != 0 {
		t.Fatal("preview reached application write dispatch", writesDispatched)
	}
	metadata, err := m.SecretMetadata(ctx, actor, "fixture")
	if err != nil || metadata.Version != 1 {
		t.Fatal("preview changed assigned secrets", metadata, err)
	}
	if names, err := storageNames(m.entries[0].storage); err != nil || len(names) != 0 {
		t.Fatal("preview wrote state", names, err)
	}
	if _, err := m.Invoke(ctx, actor, "fixture", "preview-options", json.RawMessage(`{}`)); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("preview bypassed its read-only endpoint", err)
	}
	if _, err := m.Preview(ctx, actor, "fixture", "echo", json.RawMessage(`{}`), 0, nil); err == nil {
		t.Fatal("ordinary action accepted as preview")
	}
	secret := "not-declared"
	if _, err := m.Preview(ctx, actor, "fixture", "preview-options", json.RawMessage(`{}`), 0, []SecretChange{{Name: "token", Value: &secret}}); err == nil {
		t.Fatal("preview accepted undeclared connection values")
	}
	if _, err := m.Preview(ctx, actor, "fixture", "preview-options", json.RawMessage(`[]`), 0, nil); err == nil {
		t.Fatal("preview accepted non-object input")
	}
	m.Close()
	if _, err := m.Preview(ctx, actor, "fixture", "preview-options", json.RawMessage(`{}`), 0, nil); err == nil {
		t.Fatal("closed manager accepted preview")
	}
}

func TestFormWorkflowMetadataIsValidated(t *testing.T) {
	value := previewManifest()
	if err := value.validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Manifest){
		func(value *Manifest) { value.Views[0].Components[0].Type = "button" },
		func(value *Manifest) { value.Views[0].Components[0].PreviewAction = "missing" },
		func(value *Manifest) { value.Views[0].Components[0].PreviewAction = "echo" },
		func(value *Manifest) { value.Views[0].Components[0].PreviewAction = "inspect" },
		func(value *Manifest) { value.Reports = []string{"preview-options"} },
		func(value *Manifest) { value.Views[0].Components[0].AfterAction = "missing" },
		func(value *Manifest) { value.Views[0].Components[0].AfterAction = "echo" },
		func(value *Manifest) { value.Views[0].Components[0].AfterAction = "" },
		func(value *Manifest) { value.Views[0].Components[0].CleanLabel = "bad\nlabel" },
		func(value *Manifest) { value.Views[0].Components[0].SaveConnection = true },
		func(value *Manifest) { value.Views[0].Components[0].ConnectionPreviewLabel = "Test and preview" },
	} {
		invalid := value
		invalid.Views = append([]View(nil), value.Views...)
		invalid.Views[0].Components = append([]Component(nil), value.Views[0].Components...)
		change(&invalid)
		if invalid.validate() == nil {
			t.Fatal("invalid workflow accepted")
		}
	}
}
