package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

// releaseManifest authenticates the immutable image and all executable assets
// through one workflow-bound attestation. Checksums remain a separate check.
type releaseManifest struct {
	Format  int               `json:"format"`
	Version string            `json:"version"`
	Commit  string            `json:"commit"`
	Schema  string            `json:"schema"`
	Image   string            `json:"image"`
	Assets  map[string]string `json:"assets"`
}

func lowerDigest(value string, size int) bool {
	digest, err := hex.DecodeString(value)
	return err == nil && len(digest) == size && value == strings.ToLower(value)
}

func parseReleaseManifest(data []byte, version string) (releaseManifest, error) {
	var manifest releaseManifest
	if len(data) > 64<<10 {
		return manifest, errors.New("release manifest exceeds size limit")
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return manifest, err
	}
	// A single canonical encoding rejects duplicate fields and conflicting
	// interpretations between the workflow, the verifier and the installer.
	canonical, _ := json.Marshal(manifest) // Only integers, strings and string maps.
	if !bytes.Equal(bytes.TrimSpace(data), canonical) {
		return manifest, errors.New("release manifest is not canonical")
	}
	if _, err := parseVersion(version); err != nil {
		return manifest, err
	}
	if manifest.Format != 1 || manifest.Version != version || !lowerDigest(manifest.Commit, 20) || !lowerDigest(manifest.Schema, 32) {
		return manifest, errors.New("invalid release manifest metadata")
	}
	imageDigest, validImage := strings.CutPrefix(manifest.Image, "ghcr.io/dj0rdj3/piped@sha256:")
	if !validImage || !lowerDigest(imageDigest, 32) {
		return manifest, errors.New("invalid release manifest image")
	}
	assets := []string{"piped-amd64", "piped-arm64", "piped-plugins.tar.gz", "dependency-inventory.spdx.json"}
	if len(manifest.Assets) != len(assets) {
		return manifest, errors.New("invalid release manifest asset inventory")
	}
	for _, name := range assets {
		if !lowerDigest(manifest.Assets[name], 32) {
			return manifest, fmt.Errorf("invalid release manifest digest for %s", name)
		}
	}
	return manifest, nil
}

func releaseIdentity(manifest releaseManifest) verify.CertificateIdentity {
	ref := "refs/tags/" + manifest.Version
	workflow := repository + "/.github/workflows/release.yml@" + ref
	return verify.CertificateIdentity{
		SubjectAlternativeName: verify.SubjectAlternativeNameMatcher{SubjectAlternativeName: workflow},
		Issuer:                 verify.IssuerMatcher{Issuer: "https://token.actions.githubusercontent.com"},
		Extensions: certificate.Extensions{
			BuildSignerURI:                      workflow,
			BuildSignerDigest:                   manifest.Commit,
			RunnerEnvironment:                   "github-hosted",
			SourceRepositoryURI:                 repository,
			SourceRepositoryDigest:              manifest.Commit,
			SourceRepositoryRef:                 ref,
			SourceRepositoryIdentifier:          "1470841029",
			SourceRepositoryOwnerURI:            "https://github.com/dj0rdj3",
			SourceRepositoryOwnerIdentifier:     "51521841",
			BuildConfigURI:                      workflow,
			BuildConfigDigest:                   manifest.Commit,
			BuildTrigger:                        "push",
			SourceRepositoryVisibilityAtSigning: "public",
		},
	}
}

type releaseAuthority struct {
	material root.TrustedMaterial
	verifier func(root.TrustedMaterial, ...verify.VerifierOption) (*verify.Verifier, error)
}

type releaseProofContext struct{}

// Proofs stay inside the updater process and the update's bounded context. No
// HTTP field, file setting or plugin can supply an authenticated manifest.
func releaseProof(ctx context.Context, version string) (*releaseManifest, error) {
	proofs, _ := ctx.Value(releaseProofContext{}).(map[string]*releaseManifest)
	manifest := proofs[version]
	if manifest == nil || manifest.Version != version {
		return nil, errors.New("release has no authenticated manifest")
	}
	return manifest, nil
}

func (a *Agent) authenticateRelease(ctx context.Context, current Metadata, candidate Release) (context.Context, error) {
	authority, err := a.authority(ctx)
	if err != nil {
		return nil, err
	}
	proofs := map[string]*releaseManifest{}
	for _, version := range []string{current.Version, candidate.Version} {
		manifest, err := authority.downloadManifest(ctx, a.download, version)
		if err != nil {
			return nil, err
		}
		if version == current.Version && manifest.Schema != current.Schema {
			return nil, errors.New("installed schema differs from authenticated release")
		}
		proofs[version] = manifest
	}
	return context.WithValue(ctx, releaseProofContext{}, proofs), nil
}

func (authority releaseAuthority) verifyManifest(data, proof []byte, version string) (*releaseManifest, error) {
	manifest, err := parseReleaseManifest(data, version)
	if err != nil {
		return nil, err
	}
	if len(proof) > 1<<20 {
		return nil, errors.New("release attestation exceeds size limit")
	}
	var signed bundle.Bundle
	if err := signed.UnmarshalJSON(proof); err != nil {
		return nil, fmt.Errorf("invalid release attestation: %w", err)
	}
	material := signed.GetVerificationMaterial()
	if len(material.GetTlogEntries()) > 8 || len(material.GetTimestampVerificationData().GetRfc3161Timestamps()) > 8 {
		return nil, errors.New("release attestation exceeds proof limit")
	}
	verifier, err := authority.verifier(authority.material,
		verify.WithSignedCertificateTimestamps(1),
		verify.WithTransparencyLog(1),
		verify.WithObserverTimestamps(1))
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(data)
	result, err := verifier.Verify(&signed, verify.NewPolicy(
		verify.WithArtifactDigest("sha256", digest[:]),
		verify.WithCertificateIdentity(releaseIdentity(manifest))))
	if err != nil {
		return nil, fmt.Errorf("release provenance verification failed: %w", err)
	}
	if result.Statement == nil || result.Statement.PredicateType != "https://slsa.dev/provenance/v1" {
		return nil, errors.New("release attestation is not SLSA provenance")
	}
	return &manifest, nil
}

func (authority releaseAuthority) downloadManifest(ctx context.Context, client *http.Client, version string) (*releaseManifest, error) {
	if _, err := parseVersion(version); err != nil {
		return nil, err
	}
	base := repository + "/releases/download/" + version + "/"
	data, err := get(ctx, client, base+"release-manifest.json", 64<<10)
	if err != nil {
		return nil, err
	}
	proof, err := get(ctx, client, base+"release-manifest.sigstore.json", 1<<20)
	if err != nil {
		return nil, err
	}
	return authority.verifyManifest(data, proof, version)
}
