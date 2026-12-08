package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/config"
	"piped/internal/store"
)

func TestCustomDataDirectoryDoesNotDependOnWorkingDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	directory := filepath.Join(t.TempDir(), "existing-data")
	path := configurationFixture(t, "PIPED_DATA_DIRECTORY="+directory+"\n")
	t.Setenv("PIPED_ENV_FILE", path)
	startup := defaultStartup()
	failure := errors.New("database boundary reached")
	reached := false
	startup.database = func(_ context.Context, config store.Config) (*store.Store, error) {
		reached = true
		if config.Path != filepath.Join(directory, "piped.db") || config.Driver != "sqlite" {
			t.Errorf("custom data directory was not passed to storage: %+v", config)
		}
		return nil, failure
	}
	if err := runWithStartup(nil, strings.NewReader(""), &bytes.Buffer{}, startup); !errors.Is(err, failure) || !reached {
		t.Fatalf("startup did not reach the configured storage boundary: %v", err)
	}
}

func TestConfigurationLocationDefaultsAndEnvironmentOverride(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("PIPED_ENV_FILE", "")
	for _, command := range []string{"serve", "keygen", "register"} {
		options, err := parseOptions([]string{command}, &bytes.Buffer{})
		if err != nil || options.envFile != "/var/lib/piped/.env" {
			t.Fatalf("%s did not use the system configuration path: %+v, %v", command, options, err)
		}
	}
	path := filepath.Join(t.TempDir(), "private config.env")
	t.Setenv("PIPED_ENV_FILE", path)
	var output bytes.Buffer
	if err := run([]string{"keygen"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	configuration, err := config.LoadConfiguration(path)
	if err != nil || configuration.Vault == nil || configuration.DatabasePath != "/var/lib/piped/piped.db" {
		t.Fatalf("keygen did not create usable configuration at the selected path: %+v, %v", configuration, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("configuration override lost private permissions", err)
	}
	for _, command := range []string{"serve", "register"} {
		options, err := parseOptions([]string{command}, &bytes.Buffer{})
		if err != nil || options.envFile != path {
			t.Fatalf("%s ignored PIPED_ENV_FILE: %+v, %v", command, options, err)
		}
	}
	if _, err := os.Stat(".env"); !os.IsNotExist(err) {
		t.Fatal("configuration was also written to the working directory")
	}
}

func TestConfigurationOverrideRejectsUnsafeFiles(t *testing.T) {
	path := configurationFixture(t, "PIPED_DATABASE_PATH=/private/custom.db\n")
	link := filepath.Join(t.TempDir(), "linked.env")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for _, selected := range []string{link, filepath.Dir(path)} {
		t.Setenv("PIPED_ENV_FILE", selected)
		options, err := parseOptions(nil, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := loadConfiguration(options); err == nil {
			t.Fatal("environment override bypassed configuration file checks")
		}
	}
}

func configurationFixture(t *testing.T, settings string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".env")
	if err := config.GenerateEnv(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var keyLine string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "PIPED_ENCRYPTION_KEY=") {
			keyLine = line
			break
		}
	}
	if keyLine == "" {
		t.Fatal("generated fixture has no deployment key assignment")
	}
	if err := os.WriteFile(path, []byte(keyLine+"\nPIPED_PLUGIN_DIRECTORY=\nPIPED_PLUGIN_DATA_DIRECTORY=\n"+settings), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestServerUsesEnvironmentSettings(t *testing.T) {
	path := configurationFixture(t, "PIPED_DATABASE_PATH=private/custom.db\n"+
		"PIPED_LISTEN=0.0.0.0:9090\n"+
		"PIPED_PUBLIC_URL=https://piped.example\n"+
		"PIPED_TRUSTED_PROXIES=192.0.2.5\n"+
		"PIPED_LOG_RETENTION_DAYS=30\n")
	configuration, err := loadConfiguration(cliOptions{command: "serve", envFile: path})
	if err != nil {
		t.Fatal(err)
	}
	if configuration.DatabasePath != "private/custom.db" || configuration.ListenAddress != "0.0.0.0:9090" ||
		configuration.PublicURL != "https://piped.example" || configuration.LogRetentionDays != 30 || configuration.Vault == nil {
		t.Fatal("server did not load the deployment settings")
	}
	if len(configuration.TrustedProxies) != 1 || configuration.TrustedProxies[0].String() != "192.0.2.5/32" {
		t.Fatal("server did not load the trusted proxies")
	}
}

func TestInvalidEnvironmentPreventsDatabaseCreation(t *testing.T) {
	for _, setting := range []string{
		"PIPED_LISTEN=0.0.0.0:8080\nPIPED_PUBLIC_URL=http://127.0.0.1:8080\n",
		"PIPED_LISTEN=not-an-address\n",
		"PIPED_PUBLIC_URL=https://piped.example/path\n",
		"PIPED_PUBLIC_URL=https://name:secret@piped.example\n",
		"PIPED_DEVELOPMENT=true\n",
		"PIPED_TRUSTED_PROXIES=secret\n",
	} {
		t.Run(strings.SplitN(setting, "=", 2)[0], func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("PIPED_ENV_FILE", ".env")
			path := configurationFixture(t, setting)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(".env", data, 0600); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			if err := run(nil, strings.NewReader(""), &output); err == nil {
				t.Fatal("server accepted invalid deployment settings")
			}
			if _, err := os.Stat("data"); !os.IsNotExist(err) {
				t.Fatal("invalid configuration created database files")
			}
			if strings.Contains(output.String(), "secret") {
				t.Fatal("configuration error exposed a value")
			}
		})
	}
}

func TestExplicitCLIOverridesRemainAboveEnvironmentAndFile(t *testing.T) {
	path := configurationFixture(t, "PIPED_LISTEN=127.0.0.1:8080\nPIPED_PUBLIC_URL=http://127.0.0.1:8080\n")
	t.Setenv("PIPED_LISTEN", "127.0.0.1:9090")
	t.Setenv("PIPED_PUBLIC_URL", "http://127.0.0.1:9090")
	t.Setenv("PIPED_DATABASE_DRIVER", "postgres")
	t.Setenv("PIPED_DATABASE_DSN", "environment-database-selection")
	database := filepath.Join(t.TempDir(), "private", "chosen.db")
	settings, err := loadConfiguration(cliOptions{command: "serve", envFile: path, database: database, listen: "127.0.0.1:9091", publicURL: "http://127.0.0.1:9091"})
	if err != nil || settings.DatabaseDriver != "sqlite" || settings.DatabaseDSN != "" || settings.DatabasePath != database || settings.ListenAddress != "127.0.0.1:9091" || settings.PublicURL != "http://127.0.0.1:9091" {
		t.Fatal("explicit CLI options lost priority", err)
	}
}
