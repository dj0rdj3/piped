package recovery

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"piped/internal/config"
)

// Fault injection follows the documented tar member namespace, independently of
// collection order or the implementation's filesystem calls.
type memberFaultWriter struct {
	wanted string
	hit    bool
}

func (writer *memberFaultWriter) Write(data []byte) (int, error) {
	header, err := tar.NewReader(bytes.NewReader(data)).Next()
	if err == nil && header.Name == writer.wanted {
		writer.hit = true
		return 0, errFixture
	}
	return len(data), nil
}

func archiveContentsFixture(t *testing.T) (string, *config.Configuration) {
	t.Helper()
	directory := t.TempDir()
	settings := &config.Configuration{DataDirectory: directory, PluginDirectory: filepath.Join(directory, "plugins"), PluginDataDirectory: filepath.Join(directory, "plugin-data"), PluginCAFile: filepath.Join(directory, "operator-ca.pem")}
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	server.Close()
	for name, data := range map[string][]byte{
		".env": []byte("private configuration fixture"), "operator-ca.pem": certificate,
		"plugins/example.piped-plugin":     []byte("installed package bytes"),
		"plugin-data/config/state":         []byte("private plugin state"),
		".piped-plugins-v1.0.0-beta5.json": []byte("retained official snapshot"),
	} {
		filename := filepath.Join(directory, name)
		if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(directory, ".env"), settings
}

func TestArchiveCollectionReportsEveryFailedMemberWithoutClaimingCompletion(t *testing.T) {
	env, settings := archiveContentsFixture(t)
	document, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{"manifest.json", "database.jsonl.gz", "configuration.env", "trusted-ca.pem", "plugins/example.piped-plugin", "plugin-data/config/state", "official/.piped-plugins-v1.0.0-beta5.json"} {
		t.Run(member, func(t *testing.T) {
			output := &memberFaultWriter{wanted: member}
			archive := &archiveWriter{Writer: tar.NewWriter(output)}
			err := writeArchiveContents(context.Background(), archive, document, settings, Manifest{Format: 1}, bytes.NewReader(nil), 0)
			if !output.hit || !errors.Is(err, errFixture) {
				t.Fatal("member failure was hidden or never reached", member, output.hit, err)
			}
		})
	}
	if err := writeArchive(context.Background(), &failedWriter{}, document, settings, Manifest{Format: 1}, bytes.NewReader(nil), 0); !errors.Is(err, errFixture) {
		t.Fatal("compression output failure was hidden", err)
	}
}

func TestArchiveCollectionHonorsDisabledPathsAndRejectsUnusableSources(t *testing.T) {
	env, settings := archiveContentsFixture(t)
	document, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"disabled", "absent", "missing-ca", "invalid-ca", "unreadable-root", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			selected := *settings
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch scenario {
			case "disabled":
				selected.PluginDirectory, selected.PluginDataDirectory = "", ""
			case "absent":
				selected.PluginDirectory, selected.PluginDataDirectory = filepath.Join(t.TempDir(), "missing"), ""
			case "missing-ca":
				selected.PluginCAFile = filepath.Join(t.TempDir(), "missing.pem")
			case "invalid-ca":
				selected.PluginCAFile = filepath.Join(t.TempDir(), "invalid.pem")
				if err := os.WriteFile(selected.PluginCAFile, []byte("not a PEM certificate"), 0600); err != nil {
					t.Fatal(err)
				}
			case "unreadable-root":
				selected.DataDirectory = env
			case "cancelled":
				cancel()
			}
			archive := &archiveWriter{Writer: tar.NewWriter(io.Discard)}
			err := writeArchiveContents(ctx, archive, document, &selected, Manifest{Format: 1}, bytes.NewReader(nil), 0)
			if scenario == "disabled" || scenario == "absent" {
				if err != nil {
					t.Fatal("disabled or unconfigured plugin path rejected", err)
				}
			} else if err == nil {
				t.Fatal("unusable archive source was acknowledged", scenario)
			}
		})
	}
}
