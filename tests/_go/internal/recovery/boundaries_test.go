package recovery

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"piped/internal/config"
	"piped/internal/store"
)

func TestRelocationPreservesExplicitDisablementAndLiteralDestinationCredentials(t *testing.T) {
	for _, minimal := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "minimal"}[minimal], func(t *testing.T) {
			stage := t.TempDir()
			original := filepath.Join(stage, "configuration.env")
			if err := config.GenerateEnv(original); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(original)
			if err != nil {
				t.Fatal(err)
			}
			if minimal {
				var key string
				for _, line := range strings.Split(string(data), "\n") {
					if strings.HasPrefix(line, "PIPED_ENCRYPTION_KEY=") {
						key = line
					}
				}
				if key == "" {
					t.Fatal("fixture has no deployment key")
				}
				data = []byte(key + "\n")
			} else {
				data = bytes.ReplaceAll(data, []byte("PIPED_PLUGIN_DIRECTORY=/var/lib/piped/plugins"), []byte("PIPED_PLUGIN_DIRECTORY=\"\""))
				data = bytes.ReplaceAll(data, []byte("PIPED_PLUGIN_DATA_DIRECTORY=/var/lib/piped/plugin-data"), []byte("PIPED_PLUGIN_DATA_DIRECTORY=''"))
			}
			if err := os.WriteFile(original, data, 0600); err != nil {
				t.Fatal(err)
			}
			destination := filepath.Join(t.TempDir(), "installation with spaces")
			dsn := `host=localhost dbname=restored user=operator password='a "quoted" secret' sslmode=verify-full`
			if err := relocateConfiguration(stage, "restored.env", destination, store.Config{Driver: "postgres", DSN: dsn}); err != nil {
				t.Fatal(err)
			}
			settings, err := config.LoadConfiguration(filepath.Join(stage, "restored.env"))
			if err != nil {
				t.Fatal(err)
			}
			if settings.DatabaseDriver != "postgres" || settings.DatabaseDSN != dsn || settings.DataDirectory != destination {
				t.Fatal("destination selection or literal DSN changed")
			}
			if minimal {
				if settings.PluginDirectory != filepath.Join(destination, "plugins") || settings.PluginDataDirectory != filepath.Join(destination, "plugin-data") {
					t.Fatal("missing defaults not relocated")
				}
			} else if settings.PluginDirectory != "" || settings.PluginDataDirectory != "" {
				t.Fatal("explicitly disabled plugin paths were reenabled")
			}
			preserved, err := os.ReadFile(original)
			if err != nil || !bytes.Equal(data, preserved) {
				t.Fatal("relocation changed authenticated source", err)
			}
		})
	}
}

func TestRelocationRejectsConfigurationInjectionAndReservedDestinations(t *testing.T) {
	for _, fixture := range []struct{ name, destination, dsn string }{
		{".env", "valid", "secret\nPIPED_SSH_HOST_KEY_APPROVAL=false"},
		{".env", "valid", "secret\x00suffix"}, {".env", "bad\rpath", "valid"},
		{"piped.db", "valid", "valid"}, {"configuration.env", "valid", "valid"}, {"manifest.json", "valid", "valid"},
	} {
		stage := t.TempDir()
		if err := config.GenerateEnv(filepath.Join(stage, "configuration.env")); err != nil {
			t.Fatal(err)
		}
		if err := relocateConfiguration(stage, fixture.name, fixture.destination, store.Config{Driver: "postgres", DSN: fixture.dsn}); err == nil {
			t.Fatal("unsafe destination configuration accepted", fixture.name)
		}
	}
	if err := relocateConfiguration(t.TempDir(), ".env", "destination", store.Config{}); err == nil {
		t.Fatal("missing authenticated configuration accepted")
	}
}

func TestArchiveDecodedFramingRejectsTruncationTrailingDataAndChecksumDamage(t *testing.T) {
	var raw bytes.Buffer
	archive := tar.NewWriter(&raw)
	if err := archive.WriteHeader(&tar.Header{Name: "manifest.json", Size: 2, Mode: 0600, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(archive, "{}"); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"valid-padding", "nonzero-padding", "excess-padding", "truncated-header", "truncated-body", "bad-crc", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			decoded := bytes.Clone(raw.Bytes())
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch scenario {
			case "valid-padding":
				decoded = append(decoded, make([]byte, 64*1024)...)
			case "nonzero-padding":
				decoded = append(decoded, []byte("hidden second payload")...)
			case "excess-padding":
				decoded = append(decoded, make([]byte, 64*1024+1)...)
			case "truncated-header":
				decoded = decoded[:100]
			case "truncated-body":
				decoded = decoded[:513]
			case "cancelled":
				cancel()
			}
			var packed bytes.Buffer
			compressed := gzip.NewWriter(&packed)
			if _, err := compressed.Write(decoded); err != nil {
				t.Fatal(err)
			}
			if err := compressed.Close(); err != nil {
				t.Fatal(err)
			}
			encoded := packed.Bytes()
			if scenario == "bad-crc" {
				encoded[len(encoded)-8] ^= 1
			}
			err := extractArchive(ctx, t.TempDir(), bytes.NewReader(encoded))
			if scenario == "valid-padding" {
				if err != nil {
					t.Fatal("bounded zero padding rejected", err)
				}
			} else if err == nil {
				t.Fatal("invalid decoded framing accepted", scenario)
			}
		})
	}
}

func TestExportRejectsPendingSchemaAndWrongDeploymentKeyWithoutChangingSource(t *testing.T) {
	ctx := context.Background()
	for _, scenario := range []string{"pending-schema", "wrong-key"} {
		t.Run(scenario, func(t *testing.T) {
			env, _ := installationDatabase(t, "sqlite", "")
			settings, err := config.LoadConfiguration(env)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "pending-schema" {
				db, err := sql.Open("sqlite", settings.DatabasePath)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version = (SELECT MAX(version) FROM schema_migrations)"); err != nil {
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				replacement := filepath.Join(t.TempDir(), "key.env")
				if err := config.GenerateEnv(replacement); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(replacement)
				if err != nil {
					t.Fatal(err)
				}
				var key []byte
				for line := range bytes.Lines(data) {
					if bytes.HasPrefix(line, []byte("PIPED_ENCRYPTION_KEY=")) {
						key = bytes.TrimSpace(line)
					}
				}
				original, err := os.ReadFile(env)
				if err != nil {
					t.Fatal(err)
				}
				lines := bytes.Split(original, []byte("\n"))
				for i, line := range lines {
					if bytes.HasPrefix(line, []byte("PIPED_ENCRYPTION_KEY=")) {
						lines[i] = key
					}
				}
				if err := os.WriteFile(env, bytes.Join(lines, []byte("\n")), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := store.InspectDatabaseVersion(ctx, store.Config{Driver: "sqlite", Path: settings.DatabasePath})
			if err != nil {
				t.Fatal(err)
			}
			destination := filepath.Join(t.TempDir(), "must-not-publish")
			if err := Export(ctx, env, destination, "development", []byte("separate recovery password")); err == nil {
				t.Fatal("incompatible source exported", scenario)
			}
			if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed export published output", err)
			}
			after, err := store.InspectDatabaseVersion(ctx, store.Config{Driver: "sqlite", Path: settings.DatabasePath})
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("failed export changed schema history", err)
			}
		})
	}
}

func TestExportDestinationHandlesDisabledMissingAndUnresolvablePaths(t *testing.T) {
	parent := t.TempDir()
	destination := filepath.Join(parent, "backup")
	for _, directory := range []string{"", filepath.Join(t.TempDir(), "not-created")} {
		if err := validateExportDestination(destination, &config.Configuration{PluginDirectory: directory}); err != nil {
			t.Fatal("unused source path rejected", err)
		}
	}
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if err := validateExportDestination(destination, &config.Configuration{DataDirectory: loop}); err == nil {
		t.Fatal("unresolvable data path accepted")
	}
}

func TestRecoveryRejectsNonregularSourceFilesAndOversizedEncryptedInput(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{"directory", "link"} {
		filename := filepath.Join(directory, name)
		if name == "directory" {
			if err := os.Mkdir(filename, 0700); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Symlink("directory", filename); err != nil {
			t.Fatal(err)
		}
		if err := archiveFile(context.Background(), &archiveWriter{Writer: tar.NewWriter(io.Discard)}, directory, name, "plugin-data/config/state"); err == nil {
			t.Fatal("nonregular recovery source accepted", name)
		}
	}
	oversized := filepath.Join(directory, "oversized")
	file, err := os.Create(oversized)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxEncryptedRecoveryBytes + 1); err != nil {
		file.Close()
		t.Skip("filesystem cannot represent sparse recovery boundary", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "restored", ".env")
	if err := Restore(context.Background(), oversized, target, []byte("separate recovery password"), store.Config{}); !errors.Is(err, ErrArchive) {
		t.Fatal("oversized encrypted file accepted", err)
	}
	if _, err := os.Stat(filepath.Dir(target)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("oversized input published installation", err)
	}
}

func TestRelativeRecoveryPathsFailClosedWhenWorkingDirectoryDisappears(t *testing.T) {
	existing := t.TempDir()
	working := t.TempDir()
	t.Chdir(working)
	if err := os.Remove(working); err != nil {
		t.Fatal(err)
	}
	if err := Restore(context.Background(), "archive", "destination/.env", nil, store.Config{}); err == nil {
		t.Fatal("relative restore resolved without a working directory")
	}
	if err := validateExportDestination("backup", &config.Configuration{}); err == nil {
		t.Fatal("relative export resolved without a working directory")
	}
	if err := validateExportDestination(filepath.Join(existing, "backup"), &config.Configuration{DataDirectory: "relative-data"}); err == nil {
		t.Fatal("relative source resolved without a working directory")
	}
}

func TestArchiveDirectoryRejectsAFileAsItsRoot(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(filename, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := archiveDirectory(context.Background(), &archiveWriter{Writer: tar.NewWriter(io.Discard)}, filename, "plugins"); err == nil {
		t.Fatal("file accepted as plugin root")
	}
}
