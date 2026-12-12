package update

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOfficialPluginPreparationPreservesAnUnrecognizedCandidateFile(t *testing.T) {
	directory := privateDirectory(t)
	path := filepath.Join(directory, officialSnapshotName("v1.0.1"))
	const contents = "operator-managed configuration must not be overwritten"
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	bundle := officialBundle(t, map[string][]byte{"fixture": officialArchive(t, "fixture", "1.0.0")})
	client := officialHTTP(t, bundle, bundle)
	ctx := fixtureProofContext(context.Background(), client, "v1.0.0", "v1.0.1")
	err := prepareOfficialPlugins(ctx, client, directory, "v1.0.0", "v1.0.1")
	after, readErr := os.ReadFile(path)
	if err == nil || readErr != nil || !bytes.Equal(after, []byte(contents)) {
		t.Fatal("unrecognized candidate contents were replaced", err, readErr)
	}
}
