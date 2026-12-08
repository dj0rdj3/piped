package plugins

import (
	"github.com/tetratelabs/wazero"
	"os"
)

// approvedPackage is shared, immutable code and approval lineage. A connection
// configuration never owns or duplicates its compiled module or archive bytes.
type approvedPackage struct {
	Manifest       Manifest
	SHA256         string
	files          map[string][]byte
	approvalSHA256 string
	compiled       wazero.CompiledModule
}

// configurationState owns one configuration's storage, quarantine and activity.
// The empty configuration ID is the original Default connection namespace.
type configurationState struct {
	ConfigurationID   string
	ConfigurationName string
	Enabled           bool
	State             string
	defaultRemoved    bool
	storage           *os.Root
	failures          int
	active            int
}

type entry struct {
	*approvedPackage
	configurationState
}

func newEntry(p *Package) *entry {
	return &entry{
		approvedPackage:    &approvedPackage{Manifest: p.Manifest, SHA256: p.SHA256, files: p.files, approvalSHA256: p.approvalSHA256},
		configurationState: configurationState{ConfigurationID: p.ConfigurationID, ConfigurationName: p.ConfigurationName, Enabled: p.Enabled, State: p.State},
	}
}

// packageSnapshot preserves the existing wire and scheduler contracts while
// keeping configuration state outside the immutable approved package.
func (e *entry) packageSnapshot() Package {
	return Package{Manifest: e.Manifest, SHA256: e.SHA256, files: e.files, approvalSHA256: e.approvalSHA256,
		ConfigurationID: e.ConfigurationID, ConfigurationName: e.ConfigurationName, Enabled: e.Enabled, State: e.State}
}

func (e *entry) publicCopy() Package {
	snapshot := e.packageSnapshot()
	return snapshot.publicCopy()
}

func (e *entry) id() string {
	if e.ConfigurationID != "" {
		return e.ConfigurationID
	}
	return e.Manifest.ID
}

func (e *entry) optionsID(action string) string {
	if e.Manifest.ConfigurationSync != "" && (action == "" || action == e.Manifest.ConfigurationSync) {
		return e.Manifest.ID
	}
	return e.id()
}

func (e *entry) approvalFingerprint() string {
	if e.approvalSHA256 != "" {
		return e.approvalSHA256
	}
	return e.SHA256
}
