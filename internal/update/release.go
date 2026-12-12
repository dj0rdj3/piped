// Package update checks official releases and coordinates supervised updates.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Version is set by the release build. Source builds never self-update.
var Version = "development"

const repository = "https://github.com/dj0rdj3/piped"

var versionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([A-Za-z0-9]+(?:[.-][A-Za-z0-9]+)*))?$`)
var betaPattern = regexp.MustCompile(`^(beta|rc)([0-9]+)$`)

type releaseVersion struct {
	core [3]uint64
	pre  string
}

func parseVersion(value string) (releaseVersion, error) {
	match := versionPattern.FindStringSubmatch(value)
	if len(value) > 128 || match == nil {
		return releaseVersion{}, errors.New("invalid release version")
	}
	version := releaseVersion{pre: match[4]}
	for i := range version.core {
		number, err := strconv.ParseUint(match[i+1], 10, 64)
		if err != nil {
			return releaseVersion{}, err
		}
		version.core[i] = number
	}
	return version, nil
}

func newer(left, right releaseVersion) bool {
	for i := range left.core {
		if left.core[i] != right.core[i] {
			return left.core[i] > right.core[i]
		}
	}
	if left.pre == "" || right.pre == "" {
		return left.pre == "" && right.pre != ""
	}
	// Existing releases use beta1, beta2, ...; compare that sequence numerically.
	normalize := func(value string) []string {
		value = betaPattern.ReplaceAllString(value, "$1.$2")
		return strings.Split(value, ".")
	}
	l, r := normalize(left.pre), normalize(right.pre)
	for i := 0; i < len(l) && i < len(r); i++ {
		if l[i] == r[i] {
			continue
		}
		ln, le := strconv.ParseUint(l[i], 10, 64)
		rn, re := strconv.ParseUint(r[i], 10, 64)
		if le == nil && re == nil {
			return ln > rn
		}
		if le == nil || re == nil {
			return le != nil
		}
		return l[i] > r[i]
	}
	return len(l) > len(r)
}

type Release struct {
	Version string `json:"version"`
	URL     string `json:"url"`
}

type Checker struct {
	mu      sync.Mutex
	client  *http.Client
	checked time.Time
	current string
	release Release
	err     error
}

func NewChecker() *Checker {
	return &Checker{client: &http.Client{
		Timeout:       10 * time.Second,
		Transport:     &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *Checker) Latest(ctx context.Context, current string) (Release, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current == current && time.Since(c.checked) < time.Hour {
		return c.release, c.err
	}
	c.release, c.err = c.latest(ctx, current)
	c.checked = time.Now()
	c.current = current
	return c.release, c.err
}

func (c *Checker) latest(ctx context.Context, current string) (Release, error) {
	installed, err := parseVersion(current)
	if err != nil {
		return Release{}, nil
	}
	data, err := get(ctx, c.client, "https://api.github.com/repos/dj0rdj3/piped/releases?per_page=100", 2<<20)
	if err != nil {
		return Release{}, err
	}
	var releases []struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.Unmarshal(data, &releases); err != nil {
		return Release{}, err
	}
	best, result := installed, Release{}
	for _, release := range releases {
		candidate, err := parseVersion(release.Tag)
		if err != nil || release.Draft || installed.pre == "" && (release.Prerelease || candidate.pre != "") {
			continue
		}
		if newer(candidate, best) {
			best = candidate
			result = Release{Version: release.Tag, URL: repository + "/releases/tag/" + release.Tag}
		}
	}
	return result, nil
}

func get(ctx context.Context, client *http.Client, target string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Piped-updater")
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("release server returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("release response exceeds size limit")
	}
	return data, nil
}

func downloadClient() *http.Client {
	return &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		// GitHub serves release assets through its HTTPS asset CDN.
		if len(via) > 5 || request.URL.Scheme != "https" || request.URL.User != nil || !assetHost(request.URL) {
			return errors.New("untrusted release redirect")
		}
		return nil
	}}
}

func assetHost(target *url.URL) bool {
	return target.Port() == "" && (target.Hostname() == "github.com" || target.Hostname() == "release-assets.githubusercontent.com" || target.Hostname() == "objects.githubusercontent.com")
}

func verifiedAsset(ctx context.Context, client *http.Client, version, name string, limit int64) ([]byte, error) {
	if _, err := parseVersion(version); err != nil {
		return nil, err
	}
	if name != "piped-amd64" && name != "piped-arm64" && name != "piped-plugins.tar.gz" {
		return nil, errors.New("unsupported release asset")
	}
	manifest, err := releaseProof(ctx, version)
	if err != nil {
		return nil, err
	}
	base := repository + "/releases/download/" + version + "/"
	checksums, err := get(ctx, client, base+"SHA256SUMS", 64<<10)
	if err != nil {
		return nil, err
	}
	expected := ""
	for line := range strings.Lines(string(checksums)) {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == name {
			if expected != "" {
				return nil, errors.New("duplicate asset checksum")
			}
			expected = fields[0]
		}
	}
	hash, err := hex.DecodeString(expected)
	if err != nil || len(hash) != sha256.Size {
		return nil, errors.New("missing or invalid asset checksum")
	}
	if expected != manifest.Assets[name] {
		return nil, errors.New("release checksum differs from authenticated manifest")
	}
	data, err := get(ctx, client, base+name, limit)
	if err != nil {
		return nil, err
	}
	actual := sha256.Sum256(data)
	if hex.EncodeToString(actual[:]) != expected {
		return nil, errors.New("release checksum mismatch")
	}
	return data, nil
}
