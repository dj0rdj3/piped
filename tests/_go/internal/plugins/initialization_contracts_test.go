package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"piped/internal/store"
)

func TestRuntimeInitializationRejectsConflictingSystemAndHostABI(t *testing.T) {
	for _, scenario := range []string{"system ABI conflict", "host ABI conflict"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runtime := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
			manager := &Manager{runtime: runtime, ctx: ctx, cancel: cancel}
			defer manager.Close()
			if scenario == "system ABI conflict" {
				if _, err := wasi_snapshot_preview1.Instantiate(ctx, runtime); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := runtime.NewHostModuleBuilder("piped_v1").Instantiate(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if err := manager.initialize(ctx, nil); err == nil {
				t.Fatal("unusable or conflicting runtime accepted")
			}
			if len(manager.entries) != 0 {
				t.Fatal("failed ABI setup admitted packages")
			}
		})
	}
}

func TestRuntimeCannotStartApprovedStoragePluginWithoutPrivateStorage(t *testing.T) {
	m := manifest()
	m.Backend = ""
	m.Actions = nil
	m.Capabilities = []string{"storage:read"}
	data := archive(t, m, nil)
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "fixture.piped-plugin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	config := Config{Directory: directory, Approvals: map[string]string{"fixture": hex.EncodeToString(sum[:])}, Authorize: func(context.Context, store.Actor, string) error { return nil }}
	if manager, err := New(context.Background(), config); manager != nil || err == nil {
		t.Fatal("storage grant started without storage isolation", err)
	}
}
