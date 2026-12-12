package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	protobundle "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	protocommon "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

const provenanceVersion = "v1.0.0-beta8"
const provenanceCommit = "0123456789abcdef0123456789abcdef01234567"

func manifestFixture() releaseManifest {
	return releaseManifest{Format: 1, Version: provenanceVersion, Commit: provenanceCommit, Schema: strings.Repeat("a", 64), Image: "ghcr.io/dj0rdj3/piped@sha256:" + strings.Repeat("b", 64), Assets: map[string]string{
		"piped-amd64": strings.Repeat("1", 64), "piped-arm64": strings.Repeat("2", 64), "piped-plugins.tar.gz": strings.Repeat("3", 64), "dependency-inventory.spdx.json": strings.Repeat("4", 64),
	}}
}

func TestProvenanceVerifiesRealSignedBundleAndRejectsTampering(t *testing.T) {
	fixture := newProvenanceFixture(t, provenanceVersion, provenanceCommit, nil)
	data := fixtureValue(json.Marshal(manifestFixture()))
	proof := fixture.attest(t, data, "https://slsa.dev/provenance/v1")
	manifest, err := fixture.authority.verifyManifest(data, proof, provenanceVersion)
	if err != nil || manifest.Version != provenanceVersion {
		t.Fatalf("valid signed release rejected: %+v %v", manifest, err)
	}
	// Serialize and reload the root to cover the exact material used by isolated
	// real-binary update tests, rather than relying on an in-memory-only fixture.
	encodedRoot := fixtureValue(fixture.material.MarshalJSON())
	reloaded := fixtureValue(root.NewTrustedRootFromJSON(encodedRoot))
	authority := releaseAuthority{material: reloaded, verifier: verify.NewVerifier}
	if _, err := authority.verifyManifest(data, proof, provenanceVersion); err != nil {
		t.Fatal(err)
	}
	altered := manifestFixture()
	altered.Assets["piped-amd64"] = strings.Repeat("5", 64)
	for name, pair := range map[string][2][]byte{
		"artifact digest":       {fixtureValue(json.Marshal(altered)), proof},
		"changed envelope":      {data, bytes.Replace(proof, []byte(`"payloadType":"application/vnd.in-toto+json"`), []byte(`"payloadType":"application/json"`), 1)},
		"invalid bundle":        {data, []byte(`{}`)},
		"wrong provenance type": {data, fixture.attest(t, data, "https://example.invalid/claim")},
		"oversized proof":       {data, bytes.Repeat([]byte(" "), (1<<20)+1)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := authority.verifyManifest(pair[0], pair[1], provenanceVersion); err == nil {
				t.Fatal("accepted unauthenticated release")
			}
		})
	}
	failure := errors.New("verifier initialization failed")
	authority.verifier = func(root.TrustedMaterial, ...verify.VerifierOption) (*verify.Verifier, error) { return nil, failure }
	if _, err := authority.verifyManifest(data, proof, provenanceVersion); !errors.Is(err, failure) {
		t.Fatalf("constructor error lost: %v", err)
	}
}

func TestProvenanceBindsEveryWorkflowAndRepositoryClaim(t *testing.T) {
	data := fixtureValue(json.Marshal(manifestFixture()))
	for name, claim := range map[string]int{"issuer": 8, "workflow": 9, "workflow commit": 10, "runner": 11, "repository URL": 12, "source commit": 13, "tag": 14, "repository ID": 15, "owner URL": 16, "owner ID": 17, "config URL": 18, "config commit": 19, "trigger": 20, "visibility": 22} {
		t.Run(name, func(t *testing.T) {
			fixture := newProvenanceFixture(t, provenanceVersion, provenanceCommit, func(claims map[int]string) { claims[claim] = "attacker-controlled" })
			proof := fixture.attest(t, data, "https://slsa.dev/provenance/v1")
			if _, err := fixture.authority.verifyManifest(data, proof, provenanceVersion); err == nil {
				t.Fatal("accepted mismatched workflow identity")
			}
		})
	}
}

func TestProvenanceManifestRejectsAmbiguousOrIncompleteMetadata(t *testing.T) {
	for name, modify := range map[string]func(*releaseManifest){
		"format": func(m *releaseManifest) { m.Format = 2 }, "version": func(m *releaseManifest) { m.Version = "v1.0.0-beta9" },
		"commit": func(m *releaseManifest) { m.Commit = strings.Repeat("a", 39) }, "schema": func(m *releaseManifest) { m.Schema = strings.Repeat("A", 64) },
		"image origin": func(m *releaseManifest) { m.Image = "ghcr.io/attacker/piped@sha256:" + strings.Repeat("b", 64) },
		"image tag":    func(m *releaseManifest) { m.Image = "ghcr.io/dj0rdj3/piped:beta" },
		"asset count":  func(m *releaseManifest) { delete(m.Assets, "piped-arm64") }, "asset digest": func(m *releaseManifest) { m.Assets["piped-amd64"] = "invalid" },
	} {
		t.Run(name, func(t *testing.T) {
			m := manifestFixture()
			modify(&m)
			if _, err := parseReleaseManifest(fixtureValue(json.Marshal(m)), provenanceVersion); err == nil {
				t.Fatal("accepted invalid metadata")
			}
		})
	}
	valid := fixtureValue(json.Marshal(manifestFixture()))
	for _, data := range [][]byte{[]byte("null"), []byte("{"), bytes.Repeat([]byte(" "), (64<<10)+1), append([]byte(`{"format":0,`), valid[1:]...), bytes.Replace(valid, []byte(`"format":1`), []byte(`"format":1,"extra":true`), 1)} {
		if _, err := parseReleaseManifest(data, provenanceVersion); err == nil {
			t.Fatal("accepted ambiguous manifest")
		}
	}
	if _, err := parseReleaseManifest(valid, "development"); err == nil {
		t.Fatal("accepted source-build version")
	}
}

func TestProvenanceDownloadsOnlyValidatedVersionAtOfficialOrigin(t *testing.T) {
	fixture := newProvenanceFixture(t, provenanceVersion, provenanceCommit, nil)
	data := fixtureValue(json.Marshal(manifestFixture()))
	proof := fixture.attest(t, data, "https://slsa.dev/provenance/v1")
	for _, failure := range []string{"", "release-manifest.json", "release-manifest.sigstore.json"} {
		calls := 0
		client := fixtureHTTP(t, func(r *http.Request) (int, string) {
			calls++
			expected := "https://github.com/dj0rdj3/piped/releases/download/" + provenanceVersion + "/"
			if !strings.HasPrefix(r.URL.String(), expected) {
				t.Errorf("unexpected origin %s", r.URL)
			}
			name := strings.TrimPrefix(r.URL.String(), expected)
			if name == failure {
				return 503, "unavailable"
			}
			if name == "release-manifest.json" {
				return 200, string(data)
			}
			if name == "release-manifest.sigstore.json" {
				return 200, string(proof)
			}
			t.Errorf("unexpected asset %s", name)
			return 404, "missing"
		})
		_, err := fixture.authority.downloadManifest(context.Background(), client, provenanceVersion)
		if (err != nil) != (failure != "") {
			t.Fatalf("download failure %q: %v", failure, err)
		}
		before := calls
		if _, err := fixture.authority.downloadManifest(context.Background(), client, "../../evil"); err == nil || calls != before {
			t.Fatal("requested invalid release")
		}
	}
}

func TestProvenanceRequiresCertificateLogAndObserverProofs(t *testing.T) {
	fixture := newProvenanceFixture(t, provenanceVersion, provenanceCommit, nil)
	data := fixtureValue(json.Marshal(manifestFixture()))
	proof := fixture.attest(t, data, "https://slsa.dev/provenance/v1")
	for _, mode := range []string{"no SCT root", "no log root", "other certificate authority", "missing logs", "no observer time", "bad signature", "bad inclusion proof", "too many logs", "too many timestamps"} {
		t.Run(mode, func(t *testing.T) {
			var value protobundle.Bundle
			if err := protojson.Unmarshal(proof, &value); err != nil {
				t.Fatal(err)
			}
			material := fixture.material
			switch mode {
			case "no SCT root":
				material = fixtureValue(root.NewTrustedRoot(root.TrustedRootMediaType01, material.FulcioCertificateAuthorities(), nil, nil, material.RekorLogs()))
			case "no log root":
				material = fixtureValue(root.NewTrustedRoot(root.TrustedRootMediaType01, material.FulcioCertificateAuthorities(), material.CTLogs(), nil, nil))
			case "other certificate authority":
				material = newProvenanceFixture(t, provenanceVersion, provenanceCommit, nil).material
			case "missing logs":
				value.VerificationMaterial.TlogEntries = nil
			case "no observer time":
				value.VerificationMaterial.TlogEntries[0].InclusionPromise = nil
			case "bad signature":
				value.GetDsseEnvelope().Signatures[0].Sig[0] ^= 1
			case "bad inclusion proof":
				value.VerificationMaterial.TlogEntries[0].InclusionProof.RootHash[0] ^= 1
			case "too many logs":
				entry := value.VerificationMaterial.TlogEntries[0]
				for len(value.VerificationMaterial.TlogEntries) < 9 {
					value.VerificationMaterial.TlogEntries = append(value.VerificationMaterial.TlogEntries, entry)
				}
			case "too many timestamps":
				value.VerificationMaterial.TimestampVerificationData = &protobundle.TimestampVerificationData{}
				for range 9 {
					value.VerificationMaterial.TimestampVerificationData.Rfc3161Timestamps = append(value.VerificationMaterial.TimestampVerificationData.Rfc3161Timestamps, &protocommon.RFC3161SignedTimestamp{SignedTimestamp: []byte{1}})
				}
			}
			authority := releaseAuthority{material: material, verifier: verify.NewVerifier}
			if _, err := authority.verifyManifest(data, fixtureValue(protojson.Marshal(&value)), provenanceVersion); err == nil {
				t.Fatalf("accepted %s", mode)
			}
		})
	}
	if _, err := fixture.authority.verifyManifest([]byte(`{}`), proof, provenanceVersion); err == nil {
		t.Fatal("accepted invalid manifest before verification")
	}
	if _, err := releaseProof(context.Background(), provenanceVersion); err == nil {
		t.Fatal("accepted missing authenticated context")
	}
	ctx := context.WithValue(context.Background(), releaseProofContext{}, map[string]*releaseManifest{provenanceVersion: {Version: "v1.0.0"}})
	if _, err := releaseProof(ctx, provenanceVersion); err == nil {
		t.Fatal("accepted mismatched authenticated context")
	}
}

func TestProvenancePreflightRejectsUnavailableOrIncompatibleReleasesBeforeDowntime(t *testing.T) {
	for _, mode := range []string{"trust unavailable", "proof unavailable", "installed schema mismatch", "candidate schema change", "valid"} {
		t.Run(mode, func(t *testing.T) {
			agent := newTestAgent(t, &deploymentFixture{})
			switch mode {
			case "trust unavailable":
				agent.authority = func(context.Context) (releaseAuthority, error) {
					return releaseAuthority{}, errors.New("private trust failure")
				}
			case "proof unavailable":
				agent.download = fixtureHTTP(t, func(*http.Request) (int, string) { return 404, "missing" })
			case "installed schema mismatch", "candidate schema change":
				version := "v1.0.0"
				if mode == "candidate schema change" {
					version = "v1.0.1"
				}
				fixture := newProvenanceFixture(t, version, provenanceCommit, nil)
				manifest := manifestFixture()
				manifest.Version = version
				manifest.Schema = strings.Repeat("b", 64)
				data := fixtureValue(json.Marshal(manifest))
				proof := fixture.attest(t, data, "https://slsa.dev/provenance/v1")
				original := agent.download.Transport
				previousAuthority := agent.authority
				agent.authority = func(ctx context.Context) (releaseAuthority, error) {
					base, err := previousAuthority(ctx)
					base.material = root.TrustedMaterialCollection{base.material, fixture.material}
					return base, err
				}
				agent.download.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
					if strings.Contains(r.URL.Path, "/"+version+"/release-manifest.") {
						body := data
						if strings.HasSuffix(r.URL.Path, ".sigstore.json") {
							body = proof
						}
						return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
					}
					return original.RoundTrip(r)
				})
			}
			verified, err := agent.authenticateRelease(context.Background(), Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}, Release{Version: "v1.0.1"})
			if mode == "valid" || mode == "candidate schema change" {
				if err != nil {
					t.Fatal(err)
				}
				for _, version := range []string{"v1.0.0", "v1.0.1"} {
					if _, err := releaseProof(verified, version); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "candidate schema change" {
					candidate, err := releaseProof(verified, "v1.0.1")
					if err != nil || candidate.Schema != strings.Repeat("b", 64) {
						t.Fatal("authenticated candidate schema was not preserved for checkpoint preparation", err)
					}
				}
			} else {
				if err == nil || verified != nil {
					t.Fatalf("accepted %s", mode)
				}
			}
		})
	}
}
