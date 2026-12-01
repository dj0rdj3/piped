package plugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"piped/internal/secrets"
	"piped/internal/store"
)

func approvedRuntimeFixture(t *testing.T, code []byte) Config {
	t.Helper()
	data := archive(t, manifest(), code)
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "fixture.piped-plugin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	return Config{Directory: directory, Approvals: map[string]string{"fixture": hex.EncodeToString(digest[:])}, Authorize: func(context.Context, store.Actor, string) error { return nil }}
}

func TestApprovedPackagesStillRequireSafeExecutableStartup(t *testing.T) {
	// A WASI command exports _start: () -> (). Its code can be well formed at
	// the binary level while violating the application ABI or the WASM types.
	types := section(1, []byte{1, 0x60, 0, 0})
	functions := section(3, []byte{1, 0})
	start := section(7, append(append([]byte{1}, wasmName("_start")...), 0, 0))
	emptyBody := section(10, []byte{1, 2, 0, 0x0b})
	imported := append([]byte{1}, wasmName("env")...)
	imported = append(imported, wasmName("unapproved_host_function")...)
	imported = append(imported, 0, 0)
	for _, tc := range []struct {
		name    string
		code    []byte
		allowed bool
	}{
		{"valid command", wasmModule(types, functions, start, emptyBody), true},
		{"wrong start signature", wasmModule(section(1, []byte{1, 0x60, 1, 0x7f, 0}), functions, start, emptyBody), false},
		{"missing start", wasmModule(types, functions, section(7, append(append([]byte{1}, wasmName("other")...), 0, 0)), emptyBody), false},
		{"unapproved import", wasmModule(types, section(2, imported), functions, section(7, append(append([]byte{1}, wasmName("_start")...), 0, 1)), emptyBody), false},
		{"memory above 64 MiB", wasmModule(types, functions, section(5, []byte{1, 0, 0x81, 0x08}), start, emptyBody), false},
		{"invalid function result", wasmModule(types, functions, start, section(10, []byte{1, 4, 0, 0x41, 1, 0x0b})), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, err := New(context.Background(), approvedRuntimeFixture(t, tc.code))
			if manager != nil {
				defer manager.Close()
			}
			if !tc.allowed {
				if err == nil || manager != nil {
					t.Fatal("approval bypassed executable startup validation")
				}
				return
			}
			if err != nil || manager == nil {
				t.Fatal("valid startup rejected", err)
			}
			packages, err := manager.List(context.Background(), store.Actor{})
			if err != nil || len(packages) != 1 || !packages[0].Enabled || packages[0].Manifest.ID != "fixture" {
				t.Fatal("valid executable was not available", err)
			}
		})
	}
}

func TestRuntimeInitializationRequiresAuthorityAndAnAvailableMatchingVault(t *testing.T) {
	if manager, err := New(context.Background(), Config{}); err == nil || manager != nil {
		t.Fatal("runtime initialized without an authorizer")
	}
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "data", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	vault, err := secrets.New(bytes.Repeat([]byte{43}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.VerifyVault(context.Background(), vault); err != nil {
		t.Fatal(err)
	}
	wrong, err := secrets.New(bytes.Repeat([]byte{44}, 32))
	if err != nil {
		t.Fatal(err)
	}
	config := Config{Store: db, Vault: wrong, Authorize: func(context.Context, store.Actor, string) error { return nil }}
	if manager, err := New(context.Background(), config); err == nil || manager != nil {
		t.Fatal("runtime initialized against a different deployment vault")
	}
	config.Vault = vault
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if manager, err := New(context.Background(), config); err == nil || manager != nil {
		t.Fatal("runtime ignored unavailable storage during vault verification")
	}
}
