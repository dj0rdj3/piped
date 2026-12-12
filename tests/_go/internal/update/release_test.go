package update

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fixtureHTTP(t *testing.T, handle func(*http.Request) (int, string)) *http.Client {
	t.Helper()
	return &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.Header.Get("User-Agent") != "Piped-updater" {
			t.Errorf("unsafe release request: %s", r.URL)
		}
		status, body := handle(r)
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: r}, nil
	})}
}

func TestVersionOrderAndValidation(t *testing.T) {
	for _, input := range []string{"", "development", "v01.0.0", "v1.0", "v1.0.0/../../evil", "v18446744073709551616.0.0", "v1.0.0-" + strings.Repeat("x", 128)} {
		if _, err := parseVersion(input); err == nil {
			t.Errorf("accepted invalid tag %q", input)
		}
	}
	for _, pair := range [][2]string{
		{"v2.0.0", "v1.99.99"}, {"v1.2.0", "v1.1.99"}, {"v1.0.1", "v1.0.0"},
		{"v1.0.0", "v1.0.0-beta10"}, {"v1.0.0-beta10", "v1.0.0-beta9"},
		{"v1.0.0-beta.10", "v1.0.0-beta.2"}, {"v1.0.0-rc1", "v1.0.0-beta10"},
		{"v1.0.0-beta.x", "v1.0.0-beta.9"}, {"v1.0.0-beta.1.1", "v1.0.0-beta.1"},
	} {
		left, err := parseVersion(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		right, err := parseVersion(pair[1])
		if err != nil {
			t.Fatal(err)
		}
		if !newer(left, right) || newer(right, left) || newer(left, left) {
			t.Errorf("incorrect order: %v", pair)
		}
	}
}

func TestReleaseSelectionChannelsCacheAndFailure(t *testing.T) {
	const releases = `[{"tag_name":"v1.0.0-beta9","prerelease":true},{"tag_name":"v1.0.0-beta10","prerelease":true},{"tag_name":"v0.9.1"},{"tag_name":"v9.0.0","draft":true},{"tag_name":"evil"}]`
	calls := 0
	checker := NewChecker()
	checker.client = fixtureHTTP(t, func(r *http.Request) (int, string) {
		calls++
		if r.URL.String() != "https://api.github.com/repos/dj0rdj3/piped/releases?per_page=100" {
			t.Errorf("unexpected release origin %s", r.URL)
		}
		return 200, releases
	})
	for _, current := range []string{"v1.0.0-beta5", "v1.0.0-beta5"} {
		release, err := checker.Latest(context.Background(), current)
		if err != nil || release.Version != "v1.0.0-beta10" || release.URL != "https://github.com/dj0rdj3/piped/releases/tag/v1.0.0-beta10" {
			t.Fatalf("release=%+v error=%v", release, err)
		}
	}
	if calls != 1 {
		t.Fatalf("release polling was not cached: %d", calls)
	}
	release, err := checker.Latest(context.Background(), "v0.9.0")
	if err != nil || release.Version != "v0.9.1" {
		t.Fatalf("stable installation crossed channels: %+v %v", release, err)
	}
	release, err = checker.Latest(context.Background(), "development")
	if err != nil || release.Version != "" || calls != 2 {
		t.Fatalf("source build made a release request: %+v %v calls=%d", release, err, calls)
	}
	for _, body := range []string{"not JSON", strings.Repeat(" ", 2<<20+1)} {
		checker.checked = time.Time{}
		checker.client = fixtureHTTP(t, func(*http.Request) (int, string) { return 200, body })
		if _, err := checker.Latest(context.Background(), "v1.0.0"); err == nil {
			t.Fatal("accepted invalid release response")
		}
	}
	checker.checked = time.Time{}
	checker.client = fixtureHTTP(t, func(*http.Request) (int, string) { return 429, "rate limited" })
	if _, err := checker.Latest(context.Background(), "v1.0.0"); err == nil {
		t.Fatal("ignored release service failure")
	}
	if _, err := checker.Latest(context.Background(), "v1.0.0"); err == nil {
		t.Fatal("failure cache lost error")
	}
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("truncated response") }
func (failingBody) Close() error             { return nil }

func TestReleaseHTTPBoundsAndRedirects(t *testing.T) {
	if _, err := get(context.Background(), NewChecker().client, "http://[", 1); err == nil {
		t.Fatal("accepted invalid target")
	}
	client := &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") })}
	if _, err := get(context.Background(), client, "https://github.com/x", 1); err == nil {
		t.Fatal("ignored transport error")
	}
	client.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: failingBody{}, Header: make(http.Header)}, nil
	})
	if _, err := get(context.Background(), client, "https://github.com/x", 1); err == nil {
		t.Fatal("ignored truncated response")
	}
	if err := NewChecker().client.CheckRedirect(&http.Request{}, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatal(err)
	}
	redirect := downloadClient().CheckRedirect
	for _, target := range []string{"https://github.com/a", "https://release-assets.githubusercontent.com/a", "https://objects.githubusercontent.com/a"} {
		parsed, _ := url.Parse(target)
		if err := redirect(&http.Request{URL: parsed}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{"http://github.com/a", "https://evil.example/a", "https://github.com.evil.example/a", "https://user@github.com/a", "https://github.com:443/a"} {
		parsed, _ := url.Parse(target)
		if err := redirect(&http.Request{URL: parsed}, nil); err == nil {
			t.Fatalf("unsafe redirect accepted: %s", target)
		}
	}
	parsed, _ := url.Parse("https://github.com/a")
	if err := redirect(&http.Request{URL: parsed}, make([]*http.Request, 6)); err == nil {
		t.Fatal("unbounded redirects")
	}
}

func TestAssetVerification(t *testing.T) {
	const asset = "verified executable bytes"
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(asset)))
	for _, scenario := range []string{"success", "checksum unavailable", "download unavailable", "checksum missing", "checksum malformed", "checksum duplicate", "checksum wrong", "download oversized", "download altered"} {
		t.Run(scenario, func(t *testing.T) {
			assetRequested := false
			client := fixtureHTTP(t, func(r *http.Request) (int, string) {
				if r.URL.Path == "/dj0rdj3/piped/releases/download/v1.2.3/SHA256SUMS" {
					switch scenario {
					case "checksum unavailable":
						return 404, "missing"
					case "checksum missing":
						return 200, hash + "  other-file\n"
					case "checksum malformed":
						return 200, "xyz  piped-amd64\n"
					case "checksum duplicate":
						return 200, hash + "  piped-amd64\n" + hash + "  piped-amd64\n"
					case "checksum wrong":
						return 200, strings.Repeat("0", 64) + "  piped-amd64\n"
					default:
						return 200, hash + "  piped-amd64\n"
					}
				}
				if r.URL.Path != "/dj0rdj3/piped/releases/download/v1.2.3/piped-amd64" {
					t.Errorf("untrusted asset target: %s", r.URL)
				}
				assetRequested = true
				if scenario == "download unavailable" {
					return 500, "failed"
				}
				if scenario == "download altered" {
					return 200, "tampered executable bytes"
				}
				return 200, asset
			})
			limit := int64(1024)
			if scenario == "download oversized" {
				limit = 1
			}
			registerAssetFixtures(t, client, func(string) map[string][]byte { return map[string][]byte{"piped-amd64": []byte(asset)} })
			data, err := verifiedAsset(fixtureProofContext(context.Background(), client, "v1.2.3"), client, "v1.2.3", "piped-amd64", limit)
			if scenario == "success" {
				if err != nil || string(data) != asset {
					t.Fatalf("%q %v", data, err)
				}
			} else if err == nil {
				t.Fatal("accepted unverifiable release")
			}
			if scenario == "download altered" && (!assetRequested || len(data) != 0 || err == nil || err.Error() != "release checksum mismatch") {
				t.Fatal("altered bytes were not rejected after authenticated checksum verification", assetRequested, err)
			}
		})
	}
	for _, pair := range [][2]string{{"evil", "piped-amd64"}, {"v1.0.0", "../../evil"}} {
		if _, err := verifiedAsset(context.Background(), NewChecker().client, pair[0], pair[1], 1); err == nil {
			t.Fatal("unsafe asset parameters accepted")
		}
	}
}
