package update

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
	"github.com/theupdateframework/go-tuf/v2/metadata"
)

// A refresh is authenticated from the verifier's embedded public-good TUF root.
// Never inherit proxy, cache paths, plugin trust exceptions or plugin CA files.
func officialReleaseAuthority(ctx context.Context) (releaseAuthority, error) {
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	fetcher := &trustFetcher{ctx: bounded, client: &http.Client{
		Timeout: 10 * time.Second, Transport: transport,
		CheckRedirect: rejectTrustRedirect,
	}}
	return loadReleaseAuthority(bounded, tuf.DefaultRoot(), fetcher)
}

func rejectTrustRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func loadReleaseAuthority(ctx context.Context, anchor []byte, fetcher *trustFetcher) (releaseAuthority, error) {
	material, err := root.FetchTrustedRootWithOptions(&tuf.Options{
		Root: anchor, RepositoryBaseURL: tuf.DefaultMirror,
		DisableLocalCache: true, Fetcher: fetcher, Context: ctx,
	})
	if err != nil {
		return releaseAuthority{}, err
	}
	return releaseAuthority{material: material, verifier: verify.NewVerifier}, nil
}

type trustFetcher struct {
	ctx      context.Context
	client   *http.Client
	requests atomic.Int32
}

func (fetcher *trustFetcher) DownloadFile(target string, maximum int64, _ time.Duration) ([]byte, error) {
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme != "https" || parsed.Host != "tuf-repo-cdn.sigstore.dev" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("untrusted release trust-root URL")
	}
	if fetcher.requests.Add(1) > 64 || maximum <= 0 {
		return nil, errors.New("release trust-root request limit exceeded")
	}
	request, err := http.NewRequestWithContext(fetcher.ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "Piped-updater")
	response, err := fetcher.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		// TUF uses an authenticated root chain and a 404 to end key rotation.
		return nil, &metadata.ErrDownloadHTTP{StatusCode: response.StatusCode, URL: target}
	}
	maximum = min(maximum, 1<<20)
	data, err := io.ReadAll(io.LimitReader(response.Body, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maximum {
		return nil, errors.New("release trust-root response exceeds size limit")
	}
	return data, nil
}
