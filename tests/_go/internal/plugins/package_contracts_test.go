package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestArchivesRejectUnexpectedFilesInvalidManifestsAndExpansionBombs(t *testing.T) {
	m := manifest()
	m.Backend = ""
	m.Actions = nil
	valid, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	invalid := m
	invalid.API = 2
	invalidJSON, err := json.Marshal(invalid)
	if err != nil {
		t.Fatal(err)
	}
	for _, files := range []map[string][]byte{
		{"manifest.json": valid, "secrets.txt": []byte("not permitted")},
		{"manifest.json": invalidJSON},
	} {
		if _, err := Inspect(makeArchive(t, files)); err == nil {
			t.Fatal("unsafe archive accepted")
		}
	}
	// A valid no-op command plus a custom section produces an exact 8 MiB
	// backend without making any other manifest or archive entry invalid.
	code := []byte{0, 97, 115, 109, 1, 0, 0, 0}
	code = append(code, section(1, []byte{1, 0x60, 0, 0})...)
	code = append(code, section(3, []byte{1, 0})...)
	code = append(code, section(7, []byte{1, 6, '_', 's', 't', 'a', 'r', 't', 0, 0})...)
	code = append(code, section(10, []byte{1, 2, 0, 0x0b})...)
	code = append(code, section(0, make([]byte, 8*1024*1024-len(code)-5))...)
	if len(code) != 8*1024*1024 {
		t.Fatal("invalid backend size fixture", len(code))
	}
	m.Backend = "backend.wasm"
	m.Views[0].Components = nil
	for i := 0; i < 4; i++ {
		m.Views[0].Components = append(m.Views[0].Components, Component{ID: fmt.Sprintf("document-%d", i), Type: "custom", Label: "Document", Document: fmt.Sprintf("ui/main-document-%d.html", i), Height: 300})
	}
	contents, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"manifest.json": contents, "backend.wasm": code}
	for i := 0; i < 3; i++ {
		files[fmt.Sprintf("ui/main-document-%d.html", i)] = bytes.Repeat([]byte("x"), 1024*1024)
	}
	for _, delta := range []int{-1, 0, 1} {
		files["ui/main-document-3.html"] = bytes.Repeat([]byte("x"), 1024*1024-len(contents)+delta)
		inspected, err := Inspect(makeArchive(t, files))
		if delta <= 0 {
			if err != nil || inspected.Manifest.ID != "fixture" {
				t.Fatal("otherwise valid package at or below 12 MiB rejected", delta, err)
			}
		} else if err == nil {
			t.Fatal("otherwise valid package above 12 MiB accepted")
		}
	}
}

func TestPackageLoadingIgnoresUnrelatedFilesAndSortsIndependentOfFilenames(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "README.txt"), []byte("deployment notes"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ file, id string }{{"a.piped-plugin", "zeta"}, {"z.piped-plugin", "alpha"}} {
		m := manifest()
		m.ID = item.id
		m.Backend = ""
		m.Actions = nil
		if err := os.WriteFile(filepath.Join(directory, item.file), archive(t, m, nil), 0600); err != nil {
			t.Fatal(err)
		}
	}
	packages, err := loadPackages(directory, nil, nil)
	if err != nil || len(packages) != 2 || packages[0].Manifest.ID != "alpha" || packages[1].Manifest.ID != "zeta" {
		t.Fatal("unstable package ordering", packages, err)
	}
	if err := os.WriteFile(filepath.Join(directory, "bad.piped-plugin"), []byte("corrupt ZIP"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPackages(directory, nil, nil); err == nil {
		t.Fatal("invalid installed archive accepted")
	}
	if manager, err := New(context.Background(), Config{Directory: directory}); manager != nil || err == nil {
		t.Fatal("runtime ignored invalid installed archive", err)
	}
}
