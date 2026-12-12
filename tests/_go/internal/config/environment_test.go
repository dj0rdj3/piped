package config

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEnvironmentOverridesFileAndUnsetSettingsFallBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	file := []byte("PIPED_LISTEN=127.0.0.1:8081\nPIPED_PUBLIC_URL=https://file.example\nPIPED_LOG_RETENTION_DAYS=30\nPIPED_TRUSTED_PROXIES=127.0.0.0/8\nPIPED_SSH_HOST_KEY_APPROVAL=false\n")
	if err := os.WriteFile(path, file, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_LISTEN", "127.0.0.1:9090")
	t.Setenv("PIPED_LOG_RETENTION_DAYS", "14")
	t.Setenv("PIPED_TRUSTED_PROXIES", "")
	t.Setenv("PIPED_SSH_HOST_KEY_APPROVAL", "")
	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	if settings.ListenAddress != "127.0.0.1:9090" || settings.PublicURL != "https://file.example" || settings.LogRetentionDays != 14 || len(settings.TrustedProxies) != 0 || !settings.SSHHostKeyApproval {
		t.Fatal("environment priority, empty semantics, or file fallback failed")
	}
	preserved, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(preserved, file) {
		t.Fatal("loading environment rewrote the private file", err)
	}
}

func TestRetentionDefaultsToThirtyDaysAndPreservesExplicitSettings(t *testing.T) {
	for _, fixture := range []struct {
		name, document, environment string
		setEnvironment              bool
		days                        int
	}{
		{name: "missing configuration", days: 30},
		{name: "omitted setting", document: "# No retention override\n", days: 30},
		{name: "empty file value", document: "PIPED_LOG_RETENTION_DAYS=\n", days: 30},
		{name: "existing seven-day configuration", document: "PIPED_LOG_RETENTION_DAYS=7\n", days: 7},
		{name: "empty environment selects default", document: "PIPED_LOG_RETENTION_DAYS=7\n", setEnvironment: true, days: 30},
		{name: "environment overrides file", document: "PIPED_LOG_RETENTION_DAYS=7\n", environment: "14", setEnvironment: true, days: 14},
		{name: "environment-only installation", environment: "7", setEnvironment: true, days: 7},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".env")
			if fixture.document != "" {
				if err := os.WriteFile(path, []byte(fixture.document), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if fixture.setEnvironment {
				t.Setenv("PIPED_LOG_RETENTION_DAYS", fixture.environment)
			}
			settings, err := LoadSettings(path)
			if err != nil || settings.LogRetentionDays != fixture.days {
				t.Fatalf("retention must be %d days: %+v, %v", fixture.days, settings, err)
			}
		})
	}
}

func TestEnvironmentOnlyInstallationAndFrozenRecoveryDocument(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-created.env")
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x53}, 32))
	dsn := `  host=localhost dbname=recovered password=' a "quoted" password '  `
	for name, value := range map[string]string{"PIPED_ENCRYPTION_KEY": key, "PIPED_DATABASE_DRIVER": "postgres", "PIPED_DATABASE_DSN": dsn, "PIPED_DATA_DIRECTORY": "/private/state", "PIPED_PLUGIN_DIRECTORY": "", "PIPED_PLUGIN_DATA_DIRECTORY": "/private/plugin-state", "PIPED_PLUGIN_APPROVALS": "", "PIPED_PLUGIN_CA_FILE": "/private/ca.pem", "PIPED_PUBLIC_URL": "https://environment.example"} {
		t.Setenv(name, value)
	}
	t.Setenv("PIPED_UNRELATED_SECRET", "must-not-enter-the-export")
	settings, document, err := LoadConfigurationDocument(path)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(document)
	if settings.DatabaseDriver != "postgres" || settings.DatabaseDSN != dsn || settings.DatabasePath != "/private/state/piped.db" || settings.PluginDirectory != "" || settings.PluginDataDirectory != "/private/plugin-state" || settings.PluginCAFile != "/private/ca.pem" || settings.Vault == nil {
		t.Fatal("environment-only settings did not govern configuration")
	}
	if bytes.Contains(document, []byte("must-not-enter-the-export")) || bytes.Contains(document, []byte("PIPED_UNRELATED_SECRET")) {
		t.Fatal("unrelated process environment entered a recovery document")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("environment-only loading created a file", err)
	}
	frozen := filepath.Join(t.TempDir(), "snapshot.env")
	if err := os.WriteFile(frozen, document, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_DATABASE_DSN", "different runtime destination")
	t.Setenv("PIPED_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x74}, 32)))
	saved, err := LoadFileConfiguration(frozen)
	if err != nil {
		t.Fatal(err)
	}
	if saved.DatabaseDSN != dsn || saved.PublicURL != "https://environment.example" {
		t.Fatal("frozen file inherited later process values")
	}
	sealed := settings.Vault.Seal("fixture", []byte("original key"))
	plain, err := saved.Vault.Open("fixture", sealed)
	defer clear(plain)
	if err != nil || string(plain) != "original key" {
		t.Fatal("effective environment key was not retained in encrypted recovery configuration", err)
	}
}

func TestEnvironmentValuesReceiveTypedValidationAndPrivateFileChecks(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("PIPED_LOG_RETENTION_DAYS=invalid-file-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_LOG_RETENTION_DAYS", "7")
	if _, err := LoadSettings(path); err != nil {
		t.Fatal("overridden typed file value took precedence", err)
	}
	for _, fixture := range []struct{ name, value string }{
		{"PIPED_LOG_RETENTION_DAYS", "0"}, {"PIPED_SSH_HOST_KEY_APPROVAL", "FALSE"}, {"PIPED_DATABASE_DRIVER", "unknown"}, {"PIPED_TRUSTED_PROXIES", "not-a-network"}, {"PIPED_ENCRYPTION_KEY", ""},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Setenv(fixture.name, fixture.value)
			if _, err := LoadSettings(path); err == nil {
				t.Fatal("invalid environment setting bypassed typed validation", fixture.name)
			}
		})
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("environment overrides bypassed private-file mode checks")
	}
}

func TestEnvironmentAndEffectiveDocumentBoundsRejectControlsAndAggregateOverflow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.env")
	for _, value := range []string{strings.Repeat("x", 4097), "bad\nvalue", "bad\rvalue", "bad\x00value"} {
		lookup := func(name string) (string, bool) { return value, name == "PIPED_PLUGIN_DIRECTORY" }
		if _, document, err := loadDocument(path, configurationOS{}, lookup, false); err == nil || len(document) != 0 {
			t.Fatal("unbounded or injected environment value accepted")
		}
	}
	lookup := func(name string) (string, bool) {
		return strings.Repeat("x", 3000), name == "PIPED_PLUGIN_DIRECTORY" || name == "PIPED_PLUGIN_DATA_DIRECTORY"
	}
	if _, document, err := loadDocument(path, configurationOS{}, lookup, false); err == nil || len(document) != 0 {
		t.Fatal("aggregate environment budget was not enforced")
	}
	for _, value := range []string{" leading and trailing ", `"literal quotes"`, `'literal quotes'`, "plain"} {
		original := map[string][]byte{"PIPED_PLUGIN_DIRECTORY": []byte(value)}
		encoded, err := configurationDocument(original)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := configurationValues(encoded)
		if err != nil || !reflect.DeepEqual(original, decoded) {
			t.Fatal("configuration document changed a literal value", err)
		}
		clear(encoded)
		clearConfigurationValues(decoded)
	}
	secret := []byte("private fixture value")
	clearConfigurationValues(map[string][]byte{"PIPED_ENCRYPTION_KEY": secret})
	if !bytes.Equal(secret, make([]byte, len(secret))) {
		t.Fatal("configuration value copies remained after cleanup")
	}
	if _, document, err := LoadConfigurationDocument(path); err == nil || len(document) != 0 {
		t.Fatal("effective export configuration accepted a missing deployment key")
	}
}
