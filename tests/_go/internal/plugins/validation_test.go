package plugins

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectValidatesBackendWithoutEnablingOrExecutingIt(t *testing.T) {
	for _, backend := range []bool{false, true} {
		m := manifest()
		m.Capabilities = nil
		if !backend {
			m.Backend = ""
			m.Actions = nil
		}
		data := archive(t, m, wasmModule())
		p, err := Inspect(data)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(data)
		if p.SHA256 != hex.EncodeToString(digest[:]) || p.Enabled || p.State != "disabled" || p.Manifest.Capabilities == nil || (!backend && p.Manifest.Actions == nil) {
			t.Fatalf("inspection changed approval or empty-list semantics: %+v", p)
		}
	}
	m := manifest()
	if _, err := Inspect(archive(t, m, []byte("not WASM"))); err == nil {
		t.Fatal("malformed backend received an approval fingerprint")
	}
	if _, err := Inspect([]byte("not a ZIP")); err == nil {
		t.Fatal("non-archive received an approval fingerprint")
	}
}

func TestPackageRejectsUnreadableMissingAndOversizedContent(t *testing.T) {
	ui := manifest()
	ui.Backend = ""
	ui.Actions = nil
	manifestJSON, err := json.Marshal(ui)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		data []byte
	}{
		{"empty archive", makeArchive(t, map[string][]byte{})},
		{"missing backend", makeArchive(t, map[string][]byte{"manifest.json": mustManifest(t, manifest())})},
		{"multiple JSON values", makeArchive(t, map[string][]byte{"manifest.json": append(bytes.Clone(manifestJSON), []byte(` {}`)...)})},
	}
	custom := ui
	custom.Views = []View{{ID: "main", Title: "Main", Components: []Component{{ID: "frame", Type: "custom", Label: "Custom", Document: "ui/main-frame.html", Height: 120}}}}
	for _, body := range [][]byte{nil, {0xff}, bytes.Repeat([]byte{'x'}, 1024*1024+1)} {
		cases = append(cases, struct {
			name string
			data []byte
		}{"invalid custom document", makeArchive(t, map[string][]byte{"manifest.json": mustManifest(t, custom), "ui/main-frame.html": body})})
	}
	var unsupported bytes.Buffer
	writer := zip.NewWriter(&unsupported)
	header := &zip.FileHeader{Name: "manifest.json", Method: 99, UncompressedSize64: uint64(len(manifestJSON)), CompressedSize64: uint64(len(manifestJSON))}
	entry, err := writer.CreateRaw(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write(manifestJSON); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	cases = append(cases, struct {
		name string
		data []byte
	}{"unsupported compression", unsupported.Bytes()})
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if _, err := Inspect(test.data); err == nil {
				t.Fatal("invalid package accepted")
			}
		})
	}
}

func TestArchiveSizeContractUsesOtherwiseValidPackages(t *testing.T) {
	// docs/PLUGINS.md allows exactly 8 MiB of compressed archive bytes. A ZIP
	// comment lets us cross only that boundary without corrupting its contents.
	backend := wasmModule(section(0, append(wasmName("padding"), bytes.Repeat([]byte{'x'}, 8*1024*1024-4096)...)))
	build := func(comment string) []byte {
		t.Helper()
		var output bytes.Buffer
		writer := zip.NewWriter(&output)
		if err := writer.SetComment(comment); err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string][]byte{"manifest.json": mustManifest(t, manifest()), "backend.wasm": backend} {
			entry, err := writer.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := entry.Write(content); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return output.Bytes()
	}
	base := len(build(""))
	for _, size := range []int{8*1024*1024 - 1, 8 * 1024 * 1024, 8*1024*1024 + 1} {
		data := build(strings.Repeat("p", size-base))
		if len(data) != size {
			t.Fatal("archive fixture has the wrong size")
		}
		_, err := Inspect(data)
		if (err == nil) != (size <= 8*1024*1024) {
			t.Fatalf("archive size %d violates the independent 8-MiB contract: %v", size, err)
		}
	}
}

func mustManifest(t *testing.T, m Manifest) []byte {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPackageDirectoryRejectsAliasesDuplicatesAndCatalogOverflow(t *testing.T) {
	m := manifest()
	m.Backend = ""
	m.Actions = nil
	data := archive(t, m, nil)
	for _, test := range []string{"symlink", "directory", "duplicate ID", "too many entries", "too many plugins"} {
		t.Run(test, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.WriteFile(filepath.Join(directory, "first.piped-plugin"), data, 0600); err != nil {
				t.Fatal(err)
			}
			switch test {
			case "symlink":
				if err := os.Symlink("first.piped-plugin", filepath.Join(directory, "alias.piped-plugin")); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(filepath.Join(directory, "folder.piped-plugin"), 0700); err != nil {
					t.Fatal(err)
				}
			case "duplicate ID":
				if err := os.WriteFile(filepath.Join(directory, "duplicate.piped-plugin"), data, 0600); err != nil {
					t.Fatal(err)
				}
			case "too many entries":
				for i := range 64 {
					if err := os.WriteFile(filepath.Join(directory, strings.Repeat("x", i+1)), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			case "too many plugins":
				for i := range 8 {
					next := m
					next.ID = "plugin-" + string(rune('a'+i))
					if err := os.WriteFile(filepath.Join(directory, next.ID+".piped-plugin"), archive(t, next, nil), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := loadPackages(directory, nil, nil); err == nil {
				t.Fatal("unsafe package directory accepted")
			}
		})
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if packages, err := loadPackages(missing, nil, nil); err != nil || len(packages) != 0 {
		t.Fatal("a fresh installation without plugins could not start", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("listing plugins unexpectedly created the directory")
	}
	if _, err := loadPackages(missing, map[string]string{"fixture": strings.Repeat("a", 64)}, nil); err == nil {
		t.Fatal("a missing approved package directory was accepted")
	}
	if _, err := loadPackages("", map[string]string{"fixture": strings.Repeat("a", 64)}, nil); err == nil {
		t.Fatal("approval without a package directory accepted")
	}
}

func TestManifestValidatesTableFormAndButtonContracts(t *testing.T) {
	for _, component := range []Component{
		{ID: "items", Type: "table", Label: "Items", Data: "items", Columns: []Column{{Key: "name", Label: "Name"}}},
		{ID: "edit", Type: "form", Label: "Edit", Action: "echo", Fields: []Field{{ID: "name", Type: "text", Label: "Name"}, {ID: "count", Type: "number", Label: "Count"}, {ID: "enabled", Type: "checkbox", Label: "Enabled"}}},
		{ID: "submit", Type: "button", Label: "Submit", Action: "echo"},
	} {
		t.Run(component.Type, func(t *testing.T) {
			m := manifest()
			m.Views[0].Components = []Component{component}
			if err := m.validate(); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, test := range []struct {
		name      string
		component Component
	}{
		{"text action", Component{Type: "text", Action: "echo"}},
		{"table missing data", Component{Type: "table", Columns: []Column{{Key: "name", Label: "Name"}}}},
		{"table missing columns", Component{Type: "table", Data: "items"}},
		{"table duplicate columns", Component{Type: "table", Data: "items", Columns: []Column{{Key: "name", Label: "Name"}, {Key: "name", Label: "Name"}}}},
		{"table invalid key", Component{Type: "table", Data: "items", Columns: []Column{{Key: "../name", Label: "Name"}}}},
		{"form missing action", Component{Type: "form"}},
		{"form duplicate fields", Component{Type: "form", Action: "echo", Fields: []Field{{ID: "name", Type: "text", Label: "Name"}, {ID: "name", Type: "text", Label: "Name"}}}},
		{"form executable field", Component{Type: "form", Action: "echo", Fields: []Field{{ID: "name", Type: "script", Label: "Name"}}}},
		{"button fields", Component{Type: "button", Action: "echo", Fields: []Field{{ID: "name", Type: "text", Label: "Name"}}}},
		{"text document", Component{Type: "text", Document: "ui/main-content.html"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := manifest()
			test.component.ID = "content"
			test.component.Label = "Content"
			m.Views[0].Components = []Component{test.component}
			if err := m.validate(); err == nil {
				t.Fatal("invalid component contract accepted")
			}
		})
	}
	for _, change := range []func(*Manifest){
		func(m *Manifest) { m.Backend = "elsewhere.wasm" },
		func(m *Manifest) { m.Capabilities = []string{"hosts:read", "hosts:read"} },
		func(m *Manifest) { m.Views = append(m.Views, m.Views[0]) },
		func(m *Manifest) { m.Views[0].Components = append(m.Views[0].Components, m.Views[0].Components[0]) },
	} {
		m := manifest()
		change(&m)
		if err := m.validate(); err == nil {
			t.Fatal("duplicate or unsupported manifest authority accepted")
		}
	}
}
