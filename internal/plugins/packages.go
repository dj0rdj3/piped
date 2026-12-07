package plugins

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"unicode/utf8"
)

const maxArchive = 8 * 1024 * 1024

type Package struct {
	ConnectionConfigured bool     `json:"connection_configured,omitempty"`
	ConfigurationID      string   `json:"configuration_id,omitempty"`
	ConfigurationName    string   `json:"configuration_name,omitempty"`
	Manifest             Manifest `json:"manifest"`
	SHA256               string   `json:"sha256"`
	Enabled              bool     `json:"enabled"`
	State                string   `json:"state"`
	files                map[string][]byte
	approvalSHA256       string
}

// Inspect validates package structure without executing code. The returned
// fingerprint is suitable for an explicit deployment approval after code review.
func Inspect(data []byte) (Package, error) {
	p, err := readPackage(data)
	if err != nil {
		return Package{}, err
	}
	if p.Manifest.Backend != "" {
		if _, err := boundModule(p.files[p.Manifest.Backend]); err != nil {
			return Package{}, err
		}
	}
	return *p, nil
}

func readPackage(data []byte) (*Package, error) {
	if len(data) > maxArchive {
		return nil, errors.New("plugin archive exceeds 8 MiB")
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errors.New("plugin must be a ZIP archive")
	}
	if len(z.File) == 0 || len(z.File) > 34 {
		return nil, errors.New("plugin archive has too many files")
	}
	files := map[string][]byte{}
	total := 0
	for _, f := range z.File {
		if !fs.ValidPath(f.Name) || strings.Contains(f.Name, "\\") || !f.Mode().IsRegular() || files[f.Name] != nil || f.UncompressedSize64 > maxArchive {
			return nil, errors.New("invalid plugin archive entry")
		}
		if f.Name != "manifest.json" && f.Name != "backend.wasm" && !(strings.HasPrefix(f.Name, "ui/") && strings.HasSuffix(f.Name, ".html")) {
			return nil, errors.New("unexpected plugin archive entry")
		}
		limit := maxArchive
		if f.Name == "manifest.json" {
			limit = 64 * 1024
		}
		if strings.HasSuffix(f.Name, ".html") {
			limit = maxDocument
		}
		reader, err := f.Open()
		if err != nil {
			return nil, errors.New("cannot read plugin archive")
		}
		contents, readErr := io.ReadAll(io.LimitReader(reader, int64(limit+1)))
		closeErr := reader.Close()
		if readErr != nil || closeErr != nil || len(contents) > limit {
			return nil, errors.New("invalid or oversized plugin archive entry")
		}
		total += len(contents)
		if total > 12*1024*1024 {
			return nil, errors.New("expanded plugin exceeds 12 MiB")
		}
		files[f.Name] = contents
	}
	p := &Package{files: files, State: "disabled"}
	if err := decode(files["manifest.json"], &p.Manifest); err != nil {
		return nil, errors.New("invalid plugin manifest JSON")
	}
	if err := p.Manifest.validate(); err != nil {
		return nil, err
	}
	if p.Manifest.Capabilities == nil {
		p.Manifest.Capabilities = []string{}
	}
	if p.Manifest.Actions == nil {
		p.Manifest.Actions = []string{}
	}
	used := map[string]bool{"manifest.json": true}
	if p.Manifest.Backend != "" {
		used[p.Manifest.Backend] = true
		if len(files[p.Manifest.Backend]) == 0 {
			return nil, errors.New("plugin backend is missing")
		}
	}
	for _, view := range p.Manifest.Views {
		for _, c := range view.Components {
			if c.Type != "custom" {
				continue
			}
			if len(files[c.Document]) == 0 || !utf8.Valid(files[c.Document]) {
				return nil, errors.New("custom view document is missing or not UTF-8")
			}
			used[c.Document] = true
		}
	}
	if len(used) != len(files) {
		return nil, errors.New("plugin archive contains unreferenced files")
	}
	digest := sha256.Sum256(data)
	p.SHA256 = hex.EncodeToString(digest[:])
	return p, nil
}

func loadPackages(directory string, approved map[string]string, replacements map[string][]byte) ([]*Package, error) {
	if directory == "" {
		if len(approved) != 0 {
			return nil, errors.New("plugin approvals require PIPED_PLUGIN_DIRECTORY")
		}
		return nil, nil
	}
	root, err := os.OpenRoot(directory)
	if errors.Is(err, os.ErrNotExist) && len(approved) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open plugin directory: %w", err)
	}
	defer root.Close()
	directoryFile, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer directoryFile.Close()
	listing, err := directoryFile.ReadDir(65)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if len(listing) > 64 {
		return nil, errors.New("plugin directory contains too many entries")
	}
	var packages []*Package
	ids := map[string]bool{}
	for _, entry := range listing {
		if !strings.HasSuffix(entry.Name(), ".piped-plugin") {
			continue
		}
		if len(packages) >= 8 || entry.Type()&os.ModeSymlink != 0 {
			return nil, errors.New("plugin directory must contain at most eight regular plugin archives")
		}
		f, err := root.Open(entry.Name())
		if err != nil {
			return nil, err
		}
		info, statErr := f.Stat()
		if statErr != nil || !info.Mode().IsRegular() {
			_ = f.Close()
			return nil, errors.New("plugin archives must be regular files")
		}
		data, readErr := io.ReadAll(io.LimitReader(f, maxArchive+1))
		closeErr := f.Close()
		if readErr != nil || closeErr != nil {
			return nil, errors.New("cannot read plugin archive")
		}
		p, err := readPackage(data)
		if err != nil {
			return nil, fmt.Errorf("plugin archive %q: %w", entry.Name(), err)
		}
		original := p.SHA256
		if replacement := replacements[original]; replacement != nil {
			updated, err := readPackage(replacement)
			if err != nil || updated.Manifest.ID != p.Manifest.ID {
				return nil, errors.New("official plugin replacement does not match the installed package")
			}
			updated.approvalSHA256 = original
			p = updated
		}
		if ids[p.Manifest.ID] {
			return nil, errors.New("duplicate plugin ID")
		}
		ids[p.Manifest.ID] = true
		if digest := approved[p.Manifest.ID]; digest != "" {
			officialApproval := p.approvalSHA256 != "" && bytes.Equal(replacements[digest], replacements[original])
			if digest != original && digest != p.SHA256 && !officialApproval {
				return nil, fmt.Errorf("plugin %q does not match its approved SHA-256", p.Manifest.ID)
			}
			p.Enabled, p.State = true, "enabled"
			if p.approvalSHA256 != "" {
				p.approvalSHA256 = digest
			}
		}
		packages = append(packages, p)
	}
	for id := range approved {
		if !ids[id] {
			return nil, fmt.Errorf("approved plugin %q is missing", id)
		}
	}
	slices.SortFunc(packages, func(a, b *Package) int { return strings.Compare(a.Manifest.ID, b.Manifest.ID) })
	return packages, nil
}

// Official replacements retain the installed archive's approval identity, so
// existing schedules and notification subscriptions survive update and rollback. Ordinary
// packages still require the exact currently approved archive fingerprint.
func (p *Package) approvalFingerprint() string {
	if p.approvalSHA256 != "" {
		return p.approvalSHA256
	}
	return p.SHA256
}

// id identifies private runtime state without changing the approved manifest.
func (p *Package) id() string {
	if p.ConfigurationID != "" {
		return p.ConfigurationID
	}
	return p.Manifest.ID
}

func (p *Package) optionsID(action string) string {
	if p.Manifest.ConfigurationSync != "" && (action == "" || action == p.Manifest.ConfigurationSync) {
		return p.Manifest.ID
	}
	return p.id()
}

// publicCopy detaches all nested manifest data and omits private archive files.
func (p *Package) publicCopy() Package {
	data, _ := json.Marshal(p)
	var value Package
	_ = json.Unmarshal(data, &value)
	return value
}
