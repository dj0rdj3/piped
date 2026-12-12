package update

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"
)

func signedTrustRepository(t *testing.T, payload []byte, expired bool) ([]byte, map[string][]byte) {
	t.Helper()
	expiry := time.Now().Add(time.Hour)
	root := metadata.Root(expiry)
	signers := map[string]signature.Signer{}
	for _, role := range []string{"root", "timestamp", "snapshot", "targets"} {
		key := fixtureValue(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
		public := fixtureValue(metadata.KeyFromPublicKey(key.Public()))
		if err := root.Signed.AddKey(public, role); err != nil {
			t.Fatal(err)
		}
		signers[role] = fixtureValue(signature.LoadECDSASigner(key, crypto.SHA256))
	}
	fixtureValue(root.Sign(signers["root"]))
	anchor := fixtureValue(root.ToBytes(false))
	targets := metadata.Targets(expiry)
	targets.Signed.Targets["trusted_root.json"] = fixtureValue(metadata.TargetFile().FromBytes("trusted_root.json", payload, "sha256"))
	fixtureValue(targets.Sign(signers["targets"]))
	snapshot := metadata.Snapshot(expiry)
	fixtureValue(snapshot.Sign(signers["snapshot"]))
	if expired {
		expiry = time.Now().Add(-time.Hour)
	}
	timestamp := metadata.Timestamp(expiry)
	fixtureValue(timestamp.Sign(signers["timestamp"]))
	return anchor, map[string][]byte{"timestamp.json": fixtureValue(timestamp.ToBytes(false)), "1.snapshot.json": fixtureValue(snapshot.ToBytes(false)), "1.targets.json": fixtureValue(targets.ToBytes(false))}
}

func TestTrustRefreshAuthenticatesMetadataWithoutWritingCache(t *testing.T) {
	fixture := newProvenanceFixture(t, provenanceVersion, provenanceCommit, nil)
	payload := fixtureValue(fixture.material.MarshalJSON())
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, mode := range []string{"valid", "expired", "target changed", "invalid target", "invalid anchor"} {
		t.Run(mode, func(t *testing.T) {
			selected := payload
			if mode == "invalid target" {
				selected = []byte(`{}`)
			}
			anchor, files := signedTrustRepository(t, selected, mode == "expired")
			if mode == "invalid anchor" {
				anchor = []byte(`{}`)
			}
			reachedTarget := false
			client := fixtureHTTP(t, func(r *http.Request) (int, string) {
				if r.URL.Host != "tuf-repo-cdn.sigstore.dev" {
					t.Errorf("unexpected trust host %s", r.URL)
				}
				path := strings.TrimPrefix(r.URL.Path, "/")
				if data, ok := files[path]; ok {
					return 200, string(data)
				}
				if strings.HasSuffix(path, ".trusted_root.json") {
					reachedTarget = true
					if mode == "target changed" {
						return 200, string(append([]byte(" "), selected...))
					}
					return 200, string(selected)
				}
				if path != "2.root.json" {
					t.Errorf("unexpected trust request %q", path)
				}
				return 404, "not found"
			})
			fetcher := &trustFetcher{ctx: context.Background(), client: client}
			authority, err := loadReleaseAuthority(context.Background(), anchor, fetcher)
			if mode != "valid" {
				if err == nil {
					t.Fatalf("accepted %s", mode)
				}
				return
			}
			if err != nil || !reachedTarget {
				t.Fatalf("valid TUF chain rejected: target=%v error=%v", reachedTarget, err)
			}
			manifest := fixtureValue(jsonManifest())
			proof := fixture.attest(t, manifest, "https://slsa.dev/provenance/v1")
			if _, err := authority.verifyManifest(manifest, proof, provenanceVersion); err != nil {
				t.Fatal(err)
			}
		})
	}
	if err := filepath.WalkDir(home, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != home {
			t.Errorf("trust refresh wrote cache %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func jsonManifest() ([]byte, error) { return json.Marshal(manifestFixture()) }

type trustReadFailure struct{}

func (trustReadFailure) Read([]byte) (int, error) { return 0, errors.New("fixture body failed") }
func (trustReadFailure) Close() error             { return nil }

func TestTrustFetcherBoundsOriginsRequestsAndResponses(t *testing.T) {
	calls := 0
	body := io.ReadCloser(io.NopCloser(strings.NewReader("root")))
	status := 200
	closed := false
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("User-Agent") != "Piped-updater" {
			t.Error("missing updater identity")
		}
		if r.Context().Err() != nil {
			return nil, r.Context().Err()
		}
		if closed {
			return nil, errors.New("fixture connection failed")
		}
		return &http.Response{StatusCode: status, Body: body, Header: make(http.Header), Request: r}, nil
	})}
	fetcher := &trustFetcher{ctx: context.Background(), client: client}
	for _, target := range []string{"http://tuf-repo-cdn.sigstore.dev/root.json", "https://evil.invalid/root.json", "https://tuf-repo-cdn.sigstore.dev:443/root.json", "https://user@tuf-repo-cdn.sigstore.dev/root.json", "https://tuf-repo-cdn.sigstore.dev/root.json?key=value", "https://tuf-repo-cdn.sigstore.dev/root.json#fragment", "https://tuf-repo-cdn.sigstore.dev/%zz"} {
		if _, err := fetcher.DownloadFile(target, 100, time.Second); err == nil {
			t.Fatalf("accepted %q", target)
		}
	}
	if calls != 0 {
		t.Fatal("unsafe origins reached transport")
	}
	const target = "https://tuf-repo-cdn.sigstore.dev/root.json"
	data, err := fetcher.DownloadFile(target, 4, time.Second)
	if err != nil || string(data) != "root" {
		t.Fatalf("valid response: %q %v", data, err)
	}
	body = io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("x"), (1<<20)+1)))
	if _, err := fetcher.DownloadFile(target, 1<<30, time.Second); err == nil {
		t.Fatal("accepted oversized response")
	}
	body = trustReadFailure{}
	if _, err := fetcher.DownloadFile(target, 100, time.Second); err == nil {
		t.Fatal("lost body failure")
	}
	status = 404
	_, err = fetcher.DownloadFile(target, 100, time.Second)
	var notFound *metadata.ErrDownloadHTTP
	if !errors.As(err, &notFound) || notFound.StatusCode != 404 {
		t.Fatalf("TUF root-rotation end lost: %v", err)
	}
	status = 200
	closed = true
	if _, err := fetcher.DownloadFile(target, 100, time.Second); err == nil {
		t.Fatal("lost connection failure")
	}
	fetcher.ctx = nil
	if _, err := fetcher.DownloadFile(target, 100, time.Second); err == nil {
		t.Fatal("accepted absent context")
	}
	fetcher.ctx = context.Background()
	if _, err := fetcher.DownloadFile(target, 0, time.Second); err == nil {
		t.Fatal("accepted zero budget")
	}
	fetcher.requests.Store(64)
	if _, err := fetcher.DownloadFile(target, 100, time.Second); err == nil {
		t.Fatal("accepted excess requests")
	}
	if !errors.Is(rejectTrustRedirect(nil, nil), http.ErrUseLastResponse) {
		t.Fatal("trust roots permit redirects")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := officialReleaseAuthority(ctx); err == nil {
		t.Fatal("ignored cancelled trust refresh")
	}
}
