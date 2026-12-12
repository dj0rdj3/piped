package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReleaseMetadataProducerInteroperatesWithCryptographicVerifier(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	script := `import { readFileSync } from 'node:fs';
import { releaseMetadata } from './web/scripts/release-metadata.js';
process.stdout.write(JSON.stringify(releaseMetadata(JSON.parse(readFileSync(0,'utf8')))));`
	build := func(architecture string) map[string]any {
		return map[string]any{"GoVersion": "go1.27.4", "Path": "piped/cmd/piped", "Main": map[string]string{"Path": "piped"}, "Settings": []map[string]string{{"Key": "CGO_ENABLED", "Value": "0"}, {"Key": "GOOS", "Value": "linux"}, {"Key": "GOARCH", "Value": architecture}, {"Key": "-trimpath", "Value": "true"}}, "Deps": []any{}}
	}
	input := map[string]any{"version": provenanceVersion, "commit": provenanceCommit, "created": "2026-12-09T12:00:00Z", "image": "ghcr.io/dj0rdj3/piped@sha256:" + strings.Repeat("b", 64), "builds": map[string]any{"amd64": build("amd64"), "arm64": build("arm64")}, "metadata": map[string]Metadata{"amd64": {Version: provenanceVersion, Schema: strings.Repeat("a", 64)}, "arm64": {Version: provenanceVersion, Schema: strings.Repeat("a", 64)}}, "lock": map[string]any{"lockfileVersion": 3, "packages": map[string]any{}}, "hashes": map[string]string{"piped-amd64": strings.Repeat("1", 64), "piped-arm64": strings.Repeat("2", 64), "piped-plugins.tar.gz": strings.Repeat("3", 64)}}
	input["runtimePackages"] = map[string]string{
		"amd64": "ca-certificates-20261101-r0\nca-certificates-bundle-20261101-r0\ntzdata-2026c-r1\n",
		"arm64": "ca-certificates-20261101-r0\nca-certificates-bundle-20261101-r0\ntzdata-2026c-r1\n",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "node", "--input-type=module", "-e", script)
	command.Dir = root
	command.Stdin = bytes.NewReader(fixtureValue(json.Marshal(input)))
	data, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("metadata producer: %v: %s", err, data)
	}
	var output struct{ Manifest, Inventory string }
	if err := json.Unmarshal(data, &output); err != nil {
		t.Fatal(err)
	}
	fixture := newProvenanceFixture(t, provenanceVersion, provenanceCommit, nil)
	proof := fixture.attest(t, []byte(output.Manifest), "https://slsa.dev/provenance/v1")
	manifest, err := fixture.authority.verifyManifest([]byte(output.Manifest), proof, provenanceVersion)
	if err != nil || manifest.Commit != provenanceCommit || manifest.Schema != strings.Repeat("a", 64) || manifest.Assets["dependency-inventory.spdx.json"] != fmt.Sprintf("%x", sha256.Sum256([]byte(output.Inventory))) {
		t.Fatal("producer/verifier contract mismatch", manifest, err)
	}
}

func TestPublicSigstoreTrustRefresh(t *testing.T) {
	if os.Getenv("PIPED_PUBLIC_TRUST_TESTS") != "1" {
		t.Skip("explicit read-only public trust-root check")
	}
	authority, err := officialReleaseAuthority(context.Background())
	if err != nil || authority.material == nil {
		t.Fatal("public Sigstore trust refresh failed", err)
	}
}
