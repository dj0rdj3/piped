package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

var isolatedAssetFixtures sync.Map

func registerAssetFixtures(t *testing.T, client *http.Client, assets func(string) map[string][]byte) {
	t.Helper()
	isolatedAssetFixtures.Store(client, assets)
	t.Cleanup(func() { isolatedAssetFixtures.Delete(client) })
}

// Domain/lifecycle unit tests supply an already-authenticated manifest for their
// known synthetic bytes. Public agent and real-process sequences verify genuine
// signed bundles instead; no runtime option enables this test-only shortcut.
func fixtureProofContext(ctx context.Context, client *http.Client, versions ...string) context.Context {
	proofs := map[string]*releaseManifest{}
	for _, version := range versions {
		manifest := manifestFixture()
		manifest.Version = version
		manifest.Image = composeNewDigest
		if version == "v1.0.0" || strings.HasSuffix(version, "update-test.1") {
			manifest.Image = composeOldDigest
		}
		if strings.HasSuffix(version, "update-test.3") {
			manifest.Image = imageRepository + "@sha256:" + strings.Repeat("3", 64)
		}
		if source, ok := isolatedAssetFixtures.Load(client); ok {
			for name, data := range source.(func(string) map[string][]byte)(version) {
				digest := sha256.Sum256(data)
				manifest.Assets[name] = hex.EncodeToString(digest[:])
			}
		}
		proofs[version] = &manifest
	}
	return context.WithValue(ctx, releaseProofContext{}, proofs)
}

func preparedFixtureContext(t *testing.T, ctx context.Context, target deployment, version string) context.Context {
	t.Helper()
	var client *http.Client
	if native, ok := target.(*nativeDeployment); ok {
		client = native.download
	}
	return fixtureProofContext(ctx, client, version)
}

func signAgentFixtures(t *testing.T, agent *Agent, versions ...string) {
	signAgentFixturesWithSchema(t, agent, strings.Repeat("a", 64), versions...)
}

func signAgentFixturesWithSchema(t *testing.T, agent *Agent, schema string, versions ...string) {
	t.Helper()
	original := agent.download.Transport
	manifests := map[string][]byte{}
	proofs := map[string][]byte{}
	var materials root.TrustedMaterialCollection
	for _, version := range versions {
		selected, err := releaseProof(fixtureProofContext(context.Background(), agent.download, version), version)
		if err != nil {
			t.Fatal(err)
		}
		selected.Schema = schema
		fixture := newProvenanceFixture(t, version, provenanceCommit, nil)
		materials = append(materials, fixture.material)
		data := fixtureValue(json.Marshal(selected))
		manifests[version] = data
		proofs[version] = fixture.attest(t, data, "https://slsa.dev/provenance/v1")
	}
	agent.authority = func(context.Context) (releaseAuthority, error) {
		return releaseAuthority{material: materials, verifier: verify.NewVerifier}, nil
	}
	agent.download.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		name := path.Base(r.URL.Path)
		if name != "release-manifest.json" && name != "release-manifest.sigstore.json" {
			return original.RoundTrip(r)
		}
		version := path.Base(path.Dir(r.URL.Path))
		value, ok := manifests[version]
		if name == "release-manifest.sigstore.json" {
			value, ok = proofs[version]
		}
		if !ok {
			t.Errorf("unexpected signed fixture version %s", version)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(value)), Request: r}, nil
	})
}

func fixtureTrustOverride(t *testing.T, versions []string) (releaseBuildOverride, map[string]*provenanceFixture) {
	t.Helper()
	fixtures := map[string]*provenanceFixture{}
	var materials root.TrustedMaterialCollection
	for _, version := range versions {
		fixture := newProvenanceFixture(t, version, provenanceCommit, nil)
		fixtures[version] = fixture
		materials = append(materials, fixture.material)
	}
	material := fixtureValue(root.NewTrustedRoot(root.TrustedRootMediaType01, materials.FulcioCertificateAuthorities(), materials.CTLogs(), nil, materials.RekorLogs()))
	encoded := fixtureValue(material.MarshalJSON())
	literal := strconv.Quote(string(encoded))
	override := releaseBuildOverride{path: "internal/update/trust.go", before: "return loadReleaseAuthority(bounded, tuf.DefaultRoot(), fetcher)", after: "_ = fetcher; material, err := root.NewTrustedRootFromJSON([]byte(" + literal + ")); return releaseAuthority{material:material,verifier:verify.NewVerifier},err"}
	return override, fixtures
}

func fixtureReleaseManifest(t *testing.T, fixture *provenanceFixture, version, schema, image string, assets map[string][]byte) ([]byte, []byte) {
	t.Helper()
	manifest := manifestFixture()
	manifest.Version = version
	manifest.Schema = schema
	manifest.Image = image
	for name, value := range assets {
		digest := sha256.Sum256(value)
		manifest.Assets[name] = hex.EncodeToString(digest[:])
	}
	data := fixtureValue(json.Marshal(manifest))
	proof := fixture.attest(t, data, "https://slsa.dev/provenance/v1")
	return data, proof
}
