package recovery

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/config"
	"piped/internal/store"
)

func TestRestoredStartupRejectsDatabaseKeyAndPathOverridesBeforeConnecting(t *testing.T) {
	env, _ := installationDatabase(t, "sqlite", "")
	if err := CheckEnvironment(env); err != nil {
		t.Fatal("unchanged restored configuration rejected", err)
	}
	for _, fixture := range []struct{ name, value string }{
		{"PIPED_DATABASE_PATH", "/must-not-open/source.db"}, {"PIPED_DATA_DIRECTORY", "/must-not-use/source"},
		{"PIPED_PLUGIN_DIRECTORY", "/must-not-load/packages"}, {"PIPED_PLUGIN_DATA_DIRECTORY", "/must-not-write/storage"},
		{"PIPED_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x24}, 32))},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Setenv(fixture.name, fixture.value)
			if err := CheckEnvironment(env); err == nil || strings.Contains(err.Error(), fixture.value) {
				t.Fatal("conflicting restore override accepted or disclosed", fixture.name, err)
			}
		})
	}
	t.Run("database-selection", func(t *testing.T) {
		t.Setenv("PIPED_DATABASE_DRIVER", "postgres")
		t.Setenv("PIPED_DATABASE_DSN", "host=must-not-connect password=private-fixture")
		if err := CheckEnvironment(env); err == nil || strings.Contains(err.Error(), "private-fixture") {
			t.Fatal("restore reopened an ambient database or disclosed its DSN", err)
		}
	})
	t.Run("invalid-runtime-key", func(t *testing.T) {
		t.Setenv("PIPED_ENCRYPTION_KEY", "invalid-private-fixture")
		if err := CheckEnvironment(env); err == nil || strings.Contains(err.Error(), "invalid-private-fixture") {
			t.Fatal("invalid override accepted or disclosed", err)
		}
	})
	t.Setenv("PIPED_LISTEN", "127.0.0.1:9090")
	t.Setenv("PIPED_PUBLIC_URL", "https://restored.example")
	t.Setenv("PIPED_PLUGIN_DIRECTORY", "")
	t.Setenv("PIPED_PLUGIN_DATA_DIRECTORY", "")
	if err := CheckEnvironment(env); err != nil {
		t.Fatal("safe runtime choices or explicitly disabled plugin paths were refused", err)
	}
	if err := CheckEnvironment(filepath.Join(t.TempDir(), "missing.env")); err == nil {
		t.Fatal("missing restored configuration accepted")
	}
}

func TestEncryptedExportFreezesEnvironmentOnlyStateAndRestoreIgnoresAmbientSource(t *testing.T) {
	sourceEnv, _ := installationDatabase(t, "sqlite", "")
	original, err := config.LoadFileConfiguration(sourceEnv)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(sourceEnv)
	if err != nil {
		t.Fatal(err)
	}
	var key string
	for _, line := range strings.Split(string(file), "\n") {
		if strings.HasPrefix(line, "PIPED_ENCRYPTION_KEY=") {
			key = strings.TrimPrefix(line, "PIPED_ENCRYPTION_KEY=")
		}
	}
	if key == "" {
		t.Fatal("fixture deployment key was not found")
	}
	t.Setenv("PIPED_ENCRYPTION_KEY", key)
	t.Setenv("PIPED_DATA_DIRECTORY", original.DataDirectory)
	t.Setenv("PIPED_PUBLIC_URL", "https://environment-only.example")
	absent := filepath.Join(t.TempDir(), "not-created.env")
	archive := filepath.Join(t.TempDir(), "backup")
	password := []byte("environment-backed recovery fixture")
	if err := Export(context.Background(), absent, archive, "development", password); err != nil {
		t.Fatal("environment-only installation could not export", err)
	}
	t.Setenv("PIPED_ENCRYPTION_KEY", "ambient-key-must-not-apply")
	t.Setenv("PIPED_DATABASE_DRIVER", "postgres")
	t.Setenv("PIPED_DATABASE_DSN", "must-not-connect-to-source")
	destination := filepath.Join(t.TempDir(), "restored", ".env")
	if err := Restore(context.Background(), archive, destination, password, store.Config{Driver: "sqlite"}); err != nil {
		t.Fatal("archived configuration inherited source process settings", err)
	}
	restored, err := config.LoadFileConfiguration(destination)
	if err != nil {
		t.Fatal(err)
	}
	if restored.PublicURL != "https://environment-only.example" || restored.DatabaseDriver != "sqlite" || restored.DatabaseDSN != "" {
		t.Fatal("effective export values or destination selection changed")
	}
	db, err := store.Open(context.Background(), restored.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.VerifyVault(context.Background(), restored.Vault); err != nil {
		t.Fatal("environment-only deployment key was lost", err)
	}
	if user, err := db.UserByName(context.Background(), "admin"); err != nil || user.ID != 1 {
		t.Fatal("environment-only database records were lost", err)
	}
}

func TestRestoreReserveUsesOnlyExplicitCapacityEnvironment(t *testing.T) {
	source, _ := installationDatabase(t, "sqlite", "")
	archive := filepath.Join(t.TempDir(), "backup")
	passphrase := []byte("capacity restore fixture passphrase")
	if err := Export(context.Background(), source, archive, "development", passphrase); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_ENCRYPTION_KEY", "unrelated-source-key")
	t.Setenv("PIPED_DATABASE_DRIVER", "postgres")
	t.Setenv("PIPED_DATABASE_DSN", "must-not-connect")
	for _, reserve := range []string{"invalid", "-1", "1048577"} {
		t.Setenv("PIPED_MIN_FREE_DISK_MIB", reserve)
		destination := filepath.Join(t.TempDir(), "restored", ".env")
		if err := Restore(context.Background(), archive, destination, passphrase, store.Config{Driver: "sqlite"}); err == nil || !strings.Contains(err.Error(), "PIPED_MIN_FREE_DISK_MIB") {
			t.Fatal("invalid restore reserve accepted", err)
		}
		if _, err := os.Stat(destination); !os.IsNotExist(err) {
			t.Fatal("failed reserve check published a configuration", err)
		}
	}
	t.Setenv("PIPED_MIN_FREE_DISK_MIB", "0")
	destination := filepath.Join(t.TempDir(), "restored", ".env")
	if err := Restore(context.Background(), archive, destination, passphrase, store.Config{Driver: "sqlite"}); err != nil {
		t.Fatal("explicit reserve disable failed", err)
	}
}
