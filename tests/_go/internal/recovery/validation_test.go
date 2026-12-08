package recovery

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/store"
)

func fixtureRecoveryArchive(t *testing.T, members map[string][]byte, passphrase []byte) string {
	t.Helper()
	var packed bytes.Buffer
	gz := gzip.NewWriter(&packed)
	archive := tar.NewWriter(gz)
	for name, data := range members {
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(archive.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	var encrypted bytes.Buffer
	if err := sealArchive(context.Background(), &encrypted, bytes.NewReader(packed.Bytes()), passphrase); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(t.TempDir(), "fixture.piped-backup")
	if err := os.WriteFile(filename, encrypted.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return filename
}

func TestAuthenticatedRecoveryStillValidatesEveryInstallationBoundary(t *testing.T) {
	ctx := context.Background()
	env, _ := installation(t)
	passphrase := []byte("separate archive fixture secret")
	filename := filepath.Join(t.TempDir(), "genuine-backup")
	if err := Export(ctx, env, filename, "development", passphrase); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	err = decryptArchive(ctx, file, stage, passphrase)
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	original := map[string][]byte{}
	for _, name := range []string{"manifest.json", "configuration.env", "database.jsonl.gz"} {
		original[name], err = os.ReadFile(filepath.Join(stage, name))
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, scenario := range []string{"missing-manifest", "invalid-manifest", "unknown-format", "unknown-field", "trailing-manifest", "unknown-migration", "missing-configuration", "invalid-configuration", "wrong-deployment-key", "missing-snapshot", "invalid-compression", "invalid-rows", "no-administrator"} {
		t.Run(scenario, func(t *testing.T) {
			members := map[string][]byte{}
			for name, data := range original {
				members[name] = bytes.Clone(data)
			}
			switch scenario {
			case "missing-manifest":
				delete(members, "manifest.json")
			case "invalid-manifest":
				members["manifest.json"] = []byte("{invalid")
			case "unknown-format", "unknown-migration":
				var manifest Manifest
				if err := json.Unmarshal(members["manifest.json"], &manifest); err != nil {
					t.Fatal(err)
				}
				if scenario == "unknown-format" {
					manifest.Format = 999
				} else {
					manifest.Database.Migrations[0].Checksum = strings.Repeat("0", 64)
				}
				members["manifest.json"], err = json.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
			case "unknown-field":
				members["manifest.json"] = []byte(`{"format":1,"unexpected":true}`)
			case "trailing-manifest":
				members["manifest.json"] = append(members["manifest.json"], []byte(" {}")...)
			case "missing-configuration":
				delete(members, "configuration.env")
			case "invalid-configuration":
				members["configuration.env"] = []byte("PIPED_ENCRYPTION_KEY=invalid\n")
			case "wrong-deployment-key":
				lines := strings.Split(string(members["configuration.env"]), "\n")
				found := false
				for index, line := range lines {
					if strings.HasPrefix(line, "PIPED_ENCRYPTION_KEY=") {
						lines[index] = "PIPED_ENCRYPTION_KEY=" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x73}, 32))
						found = true
					}
				}
				if !found {
					t.Fatal("fixture did not replace the deployment key")
				}
				members["configuration.env"] = []byte(strings.Join(lines, "\n"))
			case "missing-snapshot":
				delete(members, "database.jsonl.gz")
			case "invalid-compression":
				members["database.jsonl.gz"] = []byte("invalid gzip")
			case "invalid-rows", "no-administrator":
				var encoded bytes.Buffer
				writer := gzip.NewWriter(&encoded)
				if scenario == "invalid-rows" {
					if _, err := io.WriteString(writer, "{invalid\n"); err != nil {
						t.Fatal(err)
					}
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				members["database.jsonl.gz"] = encoded.Bytes()
			}
			archive := fixtureRecoveryArchive(t, members, passphrase)
			parent := t.TempDir()
			target := filepath.Join(parent, "restored", ".env")
			if err := Restore(ctx, archive, target, passphrase, store.Config{}); err == nil {
				t.Fatal("authenticated invalid installation was published", scenario)
			}
			entries, err := os.ReadDir(parent)
			if err != nil || len(entries) != 0 {
				t.Fatal("failed validation retained published or plaintext staging files", entries, err)
			}
		})
	}
}
