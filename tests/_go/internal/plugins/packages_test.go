package plugins

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/store"
	"piped/pluginapi"
)

func TestSecretDeclarationsRequireUniqueNamesAndGrant(t *testing.T) {
	for _, names := range [][]string{{"token", "token"}, {"../token"}, {"Token"}} {
		m := manifest()
		m.Capabilities = []string{"secrets:read"}
		m.Secrets = names
		if err := m.validate(); err == nil {
			t.Fatal("invalid secret declaration accepted")
		}
	}
	m := manifest()
	m.Secrets = []string{"token"}
	if err := m.validate(); err == nil {
		t.Fatal("secret declaration without grant accepted")
	}
	m.Capabilities = []string{"secrets:read"}
	if err := m.validate(); err != nil {
		t.Fatal(err)
	}
	m.Secrets = make([]string, 16)
	for i := range m.Secrets {
		m.Secrets[i] = fmt.Sprintf("token-%d", i)
	}
	if err := m.validate(); err != nil {
		t.Fatalf("16 valid secret declarations rejected: %v", err)
	}
	m.Secrets = append(m.Secrets, "extra-token")
	if err := m.validate(); err == nil {
		t.Fatal("17 otherwise valid secret declarations accepted")
	}
	m.Secrets = m.Secrets[:16]
	m.Backend = ""
	m.Actions = nil
	if err := m.validate(); err == nil {
		t.Fatal("UI-only secret declaration accepted")
	}
}

func TestPackageValidationAndApproval(t *testing.T) {
	mft := manifest()
	mft.Backend = ""
	mft.Actions = []string{}
	data := archive(t, mft, nil)
	p, err := readPackage(data)
	if err != nil || p.Enabled {
		t.Fatalf("package: %v %#v", err, p)
	}
	directory := t.TempDir()
	file := filepath.Join(directory, "fixture.piped-plugin")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	approval := hex.EncodeToString(digest[:])
	for _, value := range []string{"", "fixture@" + approval} {
		approved, err := pluginapi.ParseApprovals(value)
		if err != nil {
			t.Fatal(err)
		}
		packages, err := loadPackages(directory, approved, nil)
		if err != nil || len(packages) != 1 || packages[0].Enabled != (value != "") {
			t.Fatalf("approval: %v %#v", err, packages)
		}
	}
	if _, err := loadPackages(directory, map[string]string{"fixture": strings.Repeat("0", 64)}, nil); err == nil {
		t.Fatal("unapproved replacement accepted")
	}
	if _, err := loadPackages(directory, map[string]string{"missing": approval}, nil); err == nil {
		t.Fatal("missing approved package accepted")
	}
	manager, err := New(context.Background(), Config{Directory: directory, Approvals: map[string]string{"fixture": approval}, Authorize: func(context.Context, store.Actor, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	list, err := manager.List(context.Background(), store.Actor{})
	if err != nil {
		t.Fatal(err)
	}
	list[0].Manifest.Views[0].Title = "changed"
	next, _ := manager.List(context.Background(), store.Actor{})
	if next[0].Manifest.Views[0].Title == "changed" {
		t.Fatal("caller mutated runtime manifest")
	}
}

func TestRejectHostileArchives(t *testing.T) {
	mft := manifest()
	mft.Backend = ""
	mft.Actions = []string{}
	valid, _ := json.Marshal(mft)
	fixtures := []map[string][]byte{
		{"manifest.json": valid, "../outside": []byte("x")},
		{"manifest.json": valid, "/absolute": []byte("x")},
		{"manifest.json": valid, "ui\\escape.html": []byte("x")},
		{"manifest.json": valid, "ui/unreferenced.html": []byte("x")},
		{"manifest.json": []byte(`{"api":1,"id":"fixture","unknown":true}`)},
		{"manifest.json": bytes.Repeat([]byte(" "), 64*1024+1)},
		{"manifest.json": valid, "backend.wasm": bytes.Repeat([]byte("x"), 8*1024*1024+1)},
	}
	for i, files := range fixtures {
		if _, err := readPackage(makeArchive(t, files)); err == nil {
			t.Fatalf("accepted hostile archive %d", i)
		}
	}
	var duplicate bytes.Buffer
	z := zip.NewWriter(&duplicate)
	for range 2 {
		f, _ := z.Create("manifest.json")
		_, _ = f.Write(valid)
	}
	_ = z.Close()
	if _, err := readPackage(duplicate.Bytes()); err == nil {
		t.Fatal("duplicate archive path accepted")
	}
	var symlink bytes.Buffer
	z = zip.NewWriter(&symlink)
	h := &zip.FileHeader{Name: "manifest.json"}
	h.SetMode(os.ModeSymlink | 0777)
	f, _ := z.CreateHeader(h)
	_, _ = f.Write(valid)
	_ = z.Close()
	if _, err := readPackage(symlink.Bytes()); err == nil {
		t.Fatal("archive symlink accepted")
	}
}

func TestManifestRejectsExecutableApplicationContent(t *testing.T) {
	for _, mutate := range []func(*Manifest){
		func(m *Manifest) { m.API = 2 },
		func(m *Manifest) { m.ID = "../escape" },
		func(m *Manifest) { m.Capabilities = []string{"credentials:write"} },
		func(m *Manifest) { m.Actions = append(m.Actions, "echo") },
		func(m *Manifest) { m.Views[0].Components[0].Type = "VueComponent" },
		func(m *Manifest) {
			m.Views[0].Components[0].Type = "custom"
			m.Views[0].Components[0].Document = "https://example.com/ui.html"
		},
		func(m *Manifest) {
			m.Views[0].Components[0].Type = "button"
			m.Views[0].Components[0].Action = "undeclared"
		},
		func(m *Manifest) { m.Views[0].Components[0].Label = "unsafe\nlabel" },
	} {
		m := manifest()
		mutate(&m)
		if m.validate() == nil {
			t.Fatal("invalid manifest accepted")
		}
	}
}

func section(id byte, body []byte) []byte {
	result := []byte{id}
	result = binary.AppendUvarint(result, uint64(len(body)))
	return append(result, body...)
}

func TestWASMPreflightBoundsAllocationsAndTableGrowth(t *testing.T) {
	header := []byte{0, 97, 115, 109, 1, 0, 0, 0}
	for _, body := range [][]byte{
		section(1, []byte{1, 0x60, 0xff, 0xff, 0xff, 0xff, 0x0f}),              // Huge parameter vector.
		section(2, []byte{1, 0xff, 0xff, 0xff, 0xff, 0x0f}),                    // Huge import name.
		section(4, []byte{1, 0x70, 0, 0xff, 0xff, 0xff, 0xff, 0x0f}),           // Huge table minimum.
		section(4, []byte{1, 0x70, 1, 1, 0xff, 0xff, 0xff, 0xff, 0x0f}),        // Huge table maximum.
		section(5, []byte{1, 0, 0x81, 0x08}),                                   // More than 64 MiB linear memory.
		section(10, []byte{1, 8, 1, 0xff, 0xff, 0xff, 0xff, 0x0f, 0x7f, 0x0b}), // Huge local vector.
		section(11, []byte{1, 1, 0xff, 0xff, 0xff, 0xff, 0x0f}),                // Huge data length.
	} {
		if _, err := boundModule(append(bytes.Clone(header), body...)); err == nil {
			t.Fatalf("unbounded module accepted: %x", body)
		}
	}
	bounded, err := boundModule(append(bytes.Clone(header), section(4, []byte{1, 0x70, 0, 1})...))
	if err != nil || !bytes.Equal(bounded, append(bytes.Clone(header), section(4, []byte{1, 0x70, 1, 1, 0x80, 0x80, 2})...)) {
		t.Fatalf("table growth not bounded: %x %v", bounded, err)
	}
}

func TestPackageSnapshotsCustomDocuments(t *testing.T) {
	mft := manifest()
	mft.Backend = ""
	mft.Actions = []string{}
	mft.Views[0].Components = []Component{{ID: "custom", Type: "custom", Label: "Custom", Document: "ui/main-custom.html", Height: 300}}
	m := fixtureManager(t, mft, nil, Config{})
	document, err := m.Document(context.Background(), store.Actor{}, "fixture", "main", "custom")
	if err != nil {
		t.Fatal(err)
	}
	original := bytes.Clone(document)
	document[0] = 'x'
	if err := os.WriteFile(filepath.Join(m.config.Directory, "fixture.piped-plugin"), []byte("changed on disk"), 0600); err != nil {
		t.Fatal(err)
	}
	document, err = m.Document(context.Background(), store.Actor{}, "fixture", "main", "custom")
	if err != nil || !bytes.Equal(document, original) {
		t.Fatal("running package changed after approval")
	}
	if _, err := m.Document(context.Background(), store.Actor{}, "fixture", "main", "../custom"); err == nil {
		t.Fatal("undeclared view accepted")
	}
}

func FuzzWASMPreflight(f *testing.F) {
	f.Add([]byte{0, 97, 115, 109, 1, 0, 0, 0})
	f.Add([]byte{0, 97, 115, 109, 1, 0, 0, 0, 1, 1, 255})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 8*1024*1024 {
			t.Skip()
		}
		_, _ = boundModule(data)
	})
}
