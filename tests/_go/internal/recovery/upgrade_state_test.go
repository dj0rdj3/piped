package recovery

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"piped/internal/config"
	"piped/internal/secrets"
)

func upgradeStateFixture(t *testing.T) (*config.Configuration, []byte, *os.Root, upgradeState) {
	t.Helper()
	vault, err := secrets.New(bytes.Repeat([]byte{42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	settings := &config.Configuration{DataDirectory: t.TempDir(), Vault: vault}
	document := []byte("synthetic private installation configuration")
	root, err := openUpgradeRoot(settings, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	state := upgradeState{UpgradeStatus: UpgradeStatus{ID: upgradeRandom(), Source: "v1.0.0-beta7", Target: "v1.0.0", SourceSchema: strings.Repeat("a", 64), TargetSchema: strings.Repeat("b", 64), Phase: "creating"}, Format: 1, Binding: upgradeDigest(document), Authority: upgradeRandom(), Passphrase: upgradeRandom()}
	return settings, document, root, state
}

func TestUpgradeStateEncryptsCapabilitiesAndBindsConfigurationAndKey(t *testing.T) {
	settings, document, root, state := upgradeStateFixture(t)
	if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
		t.Fatal(err)
	}
	sealed, err := root.ReadFile("current")
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{state.Authority, state.Passphrase, state.Binding, state.Target} {
		if bytes.Contains(sealed, []byte(secret)) {
			t.Fatal("checkpoint state exposed a plaintext capability or installation detail")
		}
	}
	actual, err := readUpgradeState(root, "current", settings, document)
	if err != nil || !reflect.DeepEqual(actual, state) {
		t.Fatal("encrypted state did not round trip", err)
	}
	if _, err := readUpgradeState(root, "current", settings, []byte("another database or deployment key")); err == nil {
		t.Fatal("checkpoint could be redirected to another configuration")
	}
	otherVault, err := secrets.New(bytes.Repeat([]byte{24}, 32))
	if err != nil {
		t.Fatal(err)
	}
	other := *settings
	other.Vault = otherVault
	if _, err := readUpgradeState(root, "current", &other, document); !errors.Is(err, secrets.ErrDecrypt) {
		t.Fatal("checkpoint was accepted with another deployment key", err)
	}
	state.Phase, state.ArchiveSHA256 = "ready", strings.Repeat("c", 64)
	if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
		t.Fatal(err)
	}
	if actual, err := readUpgradeState(root, "current", settings, document); err != nil || actual.Phase != "ready" {
		t.Fatal("durable state transition was lost", err)
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil || len(entries) != 1 || entries[0].Name() != "current" {
		t.Fatal("atomic state publication leaked temporary secrets", entries, err)
	}
}

func TestUpgradeStateRejectsInvalidIdentityAndCommitClaims(t *testing.T) {
	settings, document, root, original := upgradeStateFixture(t)
	for _, scenario := range []string{"format", "operation", "authority", "passphrase", "source schema", "target schema", "binding", "same release", "empty release", "long release", "release control", "phase", "missing archive", "archive hash"} {
		t.Run(scenario, func(t *testing.T) {
			state := original
			switch scenario {
			case "format":
				state.Format = 2
			case "operation":
				state.ID = "../../database"
			case "authority":
				state.Authority = "invalid"
			case "passphrase":
				state.Passphrase = ""
			case "source schema":
				state.SourceSchema = strings.Repeat("A", 64)
			case "target schema":
				state.TargetSchema = strings.Repeat("a", 62)
			case "binding":
				state.Binding = strings.Repeat("0", 64)
			case "same release":
				state.Target = state.Source
			case "empty release":
				state.Source = ""
			case "long release":
				state.Target = "v" + strings.Repeat("1", 128)
			case "release control":
				state.Target += "\n"
			case "phase":
				state.Phase = "finished-maybe"
			case "missing archive":
				state.Phase = "committed"
			case "archive hash":
				state.ArchiveSHA256 = "unverified"
			}
			if err := writeUpgradeState(root, "current", settings, document, state); err == nil {
				t.Fatal("invalid checkpoint decision was published", scenario)
			}
		})
	}
	for _, phase := range []string{"creating", "ready", "rollback_pending", "restoring", "restored", "committed", "rolled_back"} {
		state := original
		state.Phase, state.ArchiveSHA256 = phase, strings.Repeat("c", 64)
		if err := state.validate(document); err != nil {
			t.Fatal("valid recovery phase rejected", phase, err)
		}
	}
}

func TestUpgradeStateRefusesUnsafeFilesAndDirectories(t *testing.T) {
	for _, scenario := range []string{"missing", "public file", "symlink", "oversized", "damaged ciphertext", "unknown JSON", "trailing JSON", "invalid JSON"} {
		t.Run(scenario, func(t *testing.T) {
			settings, document, root, state := upgradeStateFixture(t)
			if scenario == "missing" {
				if _, err := readUpgradeState(root, "current", settings, document); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("missing state did not remain distinguishable", err)
				}
				return
			}
			if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "public file":
				if err := root.Chmod("current", 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := root.Rename("current", "original"); err != nil {
					t.Fatal(err)
				}
				if err := root.Symlink("original", "current"); err != nil {
					t.Fatal(err)
				}
			default:
				data := []byte("damaged ciphertext")
				switch scenario {
				case "oversized":
					data = bytes.Repeat([]byte{1}, 64*1024+1)
				case "unknown JSON":
					data = settings.Vault.Seal("recovery:upgrade-state", []byte(`{"untrusted":true}`))
				case "trailing JSON":
					data = settings.Vault.Seal("recovery:upgrade-state", []byte(`{} {}`))
				case "invalid JSON":
					data = settings.Vault.Seal("recovery:upgrade-state", []byte(`{`))
				}
				if err := os.WriteFile(filepath.Join(settings.DataDirectory, upgradeDirectory, "current"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := readUpgradeState(root, "current", settings, document); err == nil {
				t.Fatal("unsafe checkpoint state was accepted", scenario)
			}
		})
	}
	for _, scenario := range []string{"public directory", "symlink directory", "file directory", "missing parent"} {
		t.Run(scenario, func(t *testing.T) {
			settings, _, _, _ := upgradeStateFixture(t)
			name := filepath.Join(settings.DataDirectory, upgradeDirectory)
			switch scenario {
			case "public directory":
				if err := os.Chmod(name, 0755); err != nil {
					t.Fatal(err)
				}
			case "symlink directory":
				if err := os.Rename(name, name+"-original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(name+"-original", name); err != nil {
					t.Fatal(err)
				}
			case "file directory":
				if err := os.Remove(name); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "missing parent":
				settings.DataDirectory += "/absent"
			}
			if opened, err := openUpgradeRoot(settings, true); err == nil || opened != nil {
				if opened != nil {
					opened.Close()
				}
				t.Fatal("unsafe checkpoint directory accepted", scenario, err)
			}
		})
	}
}
