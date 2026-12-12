package update

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/url"
	"testing"
	"time"

	ct "github.com/google/certificate-transparency-go"
	"github.com/google/certificate-transparency-go/tls"
	ctx509 "github.com/google/certificate-transparency-go/x509"
	"github.com/google/certificate-transparency-go/x509util"
	"github.com/secure-systems-lab/go-securesystemslib/dsse"
	protobundle "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	protocommon "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	protodsse "github.com/sigstore/protobuf-specs/gen/pb-go/dsse"
	protorekor "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/tlog"
	"github.com/sigstore/sigstore-go/pkg/verify"
	"github.com/sigstore/sigstore/pkg/signature"
	sigdsse "github.com/sigstore/sigstore/pkg/signature/dsse"
	"google.golang.org/protobuf/encoding/protojson"
)

// These fixtures sign real certificates, SCTs, DSSE statements and Rekor proofs.
// Only test-owned roots are injected; verification always uses sigstore-go.
type provenanceFixture struct {
	authority   releaseAuthority
	material    *root.TrustedRoot
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
	log         *ca.VirtualSigstore
}

func fixtureValue[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func newProvenanceFixture(t *testing.T, version, commit string, modify func(map[int]string)) *provenanceFixture {
	t.Helper()
	log := fixtureValue(ca.NewVirtualSigstore())
	rootCert, rootKey, err := ca.GenerateRootCa()
	if err != nil {
		t.Fatal(err)
	}
	intermediate, intermediateKey, err := ca.GenerateFulcioIntermediate(rootCert, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	leafKey := fixtureValue(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	ctKey := fixtureValue(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	ref := "refs/tags/" + version
	workflow := "https://github.com/dj0rdj3/piped/.github/workflows/release.yml@" + ref
	// Literal claims are independent of the production identity constructor.
	claims := map[int]string{
		8: "https://token.actions.githubusercontent.com", 9: workflow, 10: commit,
		11: "github-hosted", 12: "https://github.com/dj0rdj3/piped", 13: commit,
		14: ref, 15: "1470841029", 16: "https://github.com/dj0rdj3", 17: "51521841",
		18: workflow, 19: commit, 20: "push", 22: "public",
	}
	if modify != nil {
		modify(claims)
	}
	uri := fixtureValue(url.Parse(workflow))
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(42), URIs: []*url.URL{uri},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(10 * time.Minute),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
	}
	// Stable extension order makes both precertificate and final TBS identical
	// after the standard CT library removes the SCT list.
	for id := 8; id <= 22; id++ {
		if value, ok := claims[id]; ok {
			encoded := fixtureValue(asn1.Marshal(value))
			template.ExtraExtensions = append(template.ExtraExtensions, pkix.Extension{Id: asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, id}, Value: encoded})
		}
	}
	sctOID := asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 11129, 2, 4, 2}
	placeholderList := fixtureValue(x509util.MarshalSCTsIntoSCTList([]*ct.SignedCertificateTimestamp{{SCTVersion: ct.V1, Signature: ct.DigitallySigned{Algorithm: tls.SignatureAndHashAlgorithm{Hash: tls.SHA256, Signature: tls.ECDSA}, Signature: []byte{1}}}}))
	placeholder := fixtureValue(asn1.Marshal(fixtureValue(tls.Marshal(*placeholderList))))
	template.ExtraExtensions = append(template.ExtraExtensions, pkix.Extension{Id: sctOID, Value: placeholder})
	createLeaf := func() *x509.Certificate {
		der := fixtureValue(x509.CreateCertificate(rand.Reader, template, intermediate, &leafKey.PublicKey, intermediateKey))
		return fixtureValue(x509.ParseCertificate(der))
	}
	leaf := createLeaf()
	parsedLeaf := fixtureValue(ctx509.ParseCertificate(leaf.Raw))
	parsedIssuer := fixtureValue(ctx509.ParseCertificate(intermediate.Raw))
	timestamp := uint64(now.UnixMilli())
	treeLeaf := fixtureValue(ct.MerkleTreeLeafForEmbeddedSCT([]*ctx509.Certificate{parsedLeaf, parsedIssuer}, timestamp))
	ctPublic := fixtureValue(x509.MarshalPKIXPublicKey(&ctKey.PublicKey))
	logID := sha256.Sum256(ctPublic)
	sct := &ct.SignedCertificateTimestamp{SCTVersion: ct.V1, LogID: ct.LogID{KeyID: logID}, Timestamp: timestamp}
	input := fixtureValue(ct.SerializeSCTSignatureInput(*sct, ct.LogEntry{Leaf: *treeLeaf}))
	digest := sha256.Sum256(input)
	signatureBytes := fixtureValue(ecdsa.SignASN1(rand.Reader, ctKey, digest[:]))
	sct.Signature = ct.DigitallySigned{Algorithm: tls.SignatureAndHashAlgorithm{Hash: tls.SHA256, Signature: tls.ECDSA}, Signature: signatureBytes}
	list := fixtureValue(x509util.MarshalSCTsIntoSCTList([]*ct.SignedCertificateTimestamp{sct}))
	listBytes := fixtureValue(tls.Marshal(*list))
	template.ExtraExtensions[len(template.ExtraExtensions)-1].Value = fixtureValue(asn1.Marshal(listBytes))
	leaf = createLeaf()
	logs := log.RekorLogs()
	for id, entry := range logs {
		entry.ID = fixtureValue(hex.DecodeString(id))
	}
	material := fixtureValue(root.NewTrustedRoot(root.TrustedRootMediaType01,
		[]root.CertificateAuthority{&root.FulcioCertificateAuthority{Root: rootCert, Intermediates: []*x509.Certificate{intermediate}, ValidityPeriodStart: now.Add(-time.Hour), ValidityPeriodEnd: now.Add(time.Hour), URI: "https://fulcio.fixture.invalid"}},
		map[string]*root.TransparencyLog{hex.EncodeToString(logID[:]): {BaseURL: "https://ct.fixture.invalid", ID: logID[:], PublicKey: &ctKey.PublicKey, HashFunc: crypto.SHA256, SignatureHashFunc: crypto.SHA256, ValidityPeriodStart: now.Add(-time.Hour), ValidityPeriodEnd: now.Add(time.Hour)}},
		nil, logs))
	return &provenanceFixture{authority: releaseAuthority{material: material, verifier: verify.NewVerifier}, material: material, certificate: leaf, key: leafKey, log: log}
}

func (fixture *provenanceFixture) attest(t *testing.T, data []byte, predicate string) []byte {
	t.Helper()
	digest := sha256.Sum256(data)
	statement := map[string]any{"_type": "https://in-toto.io/Statement/v1", "subject": []any{map[string]any{"name": "release-manifest.json", "digest": map[string]string{"sha256": hex.EncodeToString(digest[:])}}}, "predicateType": predicate, "predicate": map[string]any{}}
	body := fixtureValue(json.Marshal(statement))
	signer := fixtureValue(signature.LoadECDSASigner(fixture.key, crypto.SHA256))
	envelopeSigner := fixtureValue(dsse.NewEnvelopeSigner(&sigdsse.SignerAdapter{SignatureSigner: signer, Pub: &fixture.key.PublicKey}))
	envelope := fixtureValue(envelopeSigner.SignPayload(context.Background(), "application/vnd.in-toto+json", body))
	signedBytes := fixtureValue(base64.StdEncoding.DecodeString(envelope.Signatures[0].Sig))
	entry := fixtureValue(fixture.log.GenerateTlogEntry(fixture.certificate, envelope, signedBytes, time.Now().Unix(), true))
	logEntry := entry.TransparencyLogEntry()
	logEntry.KindVersion = &protorekor.KindVersion{Kind: "dsse", Version: "0.0.1"}
	promise := fixtureValue(fixture.log.RekorSignPayload(tlog.RekorPayload{Body: base64.StdEncoding.EncodeToString(logEntry.CanonicalizedBody), IntegratedTime: logEntry.IntegratedTime, LogIndex: logEntry.LogIndex, LogID: hex.EncodeToString(logEntry.LogId.KeyId)}))
	logEntry.InclusionPromise = &protorekor.InclusionPromise{SignedEntryTimestamp: promise}
	value := &protobundle.Bundle{MediaType: "application/vnd.dev.sigstore.bundle.v0.3+json",
		VerificationMaterial: &protobundle.VerificationMaterial{Content: &protobundle.VerificationMaterial_Certificate{Certificate: &protocommon.X509Certificate{RawBytes: fixture.certificate.Raw}}, TlogEntries: []*protorekor.TransparencyLogEntry{entry.TransparencyLogEntry()}},
		Content:              &protobundle.Bundle_DsseEnvelope{DsseEnvelope: &protodsse.Envelope{Payload: body, PayloadType: envelope.PayloadType, Signatures: []*protodsse.Signature{{Sig: signedBytes}}}},
	}
	return fixtureValue(protojson.Marshal(value))
}
