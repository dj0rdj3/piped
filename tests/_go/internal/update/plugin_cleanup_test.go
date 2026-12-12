package update

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestFailedOfficialCandidateCleanupPreservesCurrentPreviousAndUnrecognizedFiles(t *testing.T) {
	directory := privateDirectory(t)
	preserved := map[string][]byte{}
	for _, version := range []string{"v1.0.0", "v1.0.1", "v1.0.2"} {
		archive := officialArchive(t, "fixture", "1.0.0")
		snapshot := officialPlugins{Version: version, Packages: map[string][]byte{"fixture": archive}, Origins: map[string]string{fmt.Sprintf("%x", sha256.Sum256(archive)): "fixture"}}
		data := fixtureValue(json.Marshal(snapshot))
		path := filepath.Join(directory, officialSnapshotName(version))
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		preserved[path] = data
	}
	malformed := filepath.Join(directory, officialSnapshotName("v1.0.3"))
	if err := os.WriteFile(malformed, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"development", "v1.0.2"}, {"v1.0.1", "../unsafe"}, {"v1.0.1", "v1.0.1"}, {"v1.0.1", "v1.0.0"}, {"v1.0.1", "v1.0.4"}} {
		if err := discardOfficialCandidate(directory, pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := discardOfficialCandidate(directory, "v1.0.1", "v1.0.3"); err == nil {
		t.Fatal("malformed snapshot silently adopted")
	}
	cleanOfficialCandidate(directory, "v1.0.1", "v1.0.3")
	for path, want := range preserved {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Fatal("protected snapshot changed", path, err)
		}
	}
	cleanOfficialCandidate(directory, "v1.0.1", "v1.0.2")
	if _, err := os.Stat(filepath.Join(directory, officialSnapshotName("v1.0.2"))); !os.IsNotExist(err) {
		t.Fatal("failed candidate retained", err)
	}
	for _, version := range []string{"v1.0.0", "v1.0.1"} {
		path := filepath.Join(directory, officialSnapshotName(version))
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, preserved[path]) {
			t.Fatal("rollback source changed", err)
		}
	}
	if got, err := os.ReadFile(malformed); err != nil || string(got) != "invalid" {
		t.Fatal("unrecognized file removed", err)
	}
}
