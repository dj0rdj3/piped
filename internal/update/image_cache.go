package update

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const imageCacheName = ".piped-image-cache.json"

type cachedImage struct {
	Digest   string `json:"digest"`
	Version  string `json:"version"`
	Previous string `json:"previous"`
	Owned    bool   `json:"owned"`
}

type imageCache struct {
	Format int                    `json:"format"`
	Images map[string]cachedImage `json:"images"`
}

func validImageID(image string) bool {
	digest, present := strings.CutPrefix(image, "sha256:")
	return present && containerIDPattern.MatchString(digest)
}

func (d *dockerDeployment) readImageCache() (imageCache, error) {
	cache := imageCache{}
	err := readUpdateState(filepath.Dir(d.pending), imageCacheName, &cache)
	if errors.Is(err, os.ErrNotExist) {
		return imageCache{Format: 1, Images: map[string]cachedImage{}}, nil
	}
	if err != nil {
		return cache, err
	}
	if cache.Format != 1 || cache.Images == nil || len(cache.Images) > 64 {
		return cache, errors.New("invalid updater image cache")
	}
	for id, image := range cache.Images {
		if !validImageID(id) || !validImageID(image.Previous) || image.Previous == id || !officialImageDigest(image.Digest) {
			return cache, errors.New("invalid updater image cache identity")
		}
		if _, err := parseVersion(image.Version); err != nil {
			return cache, err
		}
	}
	return cache, nil
}

// Snapshot all image IDs before pulling. Failure disables ownership of this
// pull: absence must be established, never inferred from a failed inspection.
func (d *dockerDeployment) imageInventory(ctx context.Context) map[string]bool {
	data, err := d.request(ctx, http.MethodGet, "/images/json?all=1", nil)
	var images []struct {
		ID string `json:"Id"`
	}
	if err == nil {
		err = json.Unmarshal(data, &images)
	}
	if err != nil || images == nil || len(images) > 16384 {
		slog.Warn("image cache ownership unavailable; existing images will be preserved")
		return nil
	}
	existing := map[string]bool{}
	for _, image := range images {
		if !validImageID(image.ID) {
			slog.Warn("image cache inventory contains an invalid identity; existing images will be preserved")
			return nil
		}
		existing[image.ID] = true
	}
	return existing
}

func (d *dockerDeployment) rememberImage(release Release, digest string, existing map[string]bool) error {
	if _, err := parseVersion(release.Version); err != nil {
		return err
	}
	if !officialImageDigest(digest) {
		return errors.New("invalid cached release digest")
	}
	cache, err := d.readImageCache()
	if err != nil {
		return err
	}
	if !validImageID(d.old.Image) || !validImageID(d.image) || d.old.Image == d.image {
		return errors.New("invalid image replacement identity")
	}
	image := cachedImage{Digest: digest, Version: release.Version, Previous: d.old.Image, Owned: existing != nil && !existing[d.image]}
	if previous, present := cache.Images[d.image]; present {
		image.Owned = previous.Owned
		if previous == image {
			return nil
		}
	}
	cache.Images[d.image] = image
	if len(cache.Images) > 64 {
		return errors.New("updater image cache exceeds its bound")
	}
	return writeUpdateState(filepath.Dir(d.pending), imageCacheName, cache)
}

// Reclaim only authenticated images first introduced by this updater. Retain
// current and immediately previous images. Shared or operator-tagged images
// permanently leave updater ownership. Never prune globally or delete by ID.
func (d *dockerDeployment) pruneImages(ctx context.Context) error {
	if _, err := os.Lstat(d.pending); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cache, err := d.readImageCache()
	if err != nil {
		return err
	}
	if len(cache.Images) == 0 {
		return nil
	}
	current, err := d.inspect(ctx, d.name)
	if err != nil {
		return err
	}
	if !validImageID(current.Image) {
		return errors.New("invalid current image identity during cleanup")
	}
	previous := cache.Images[current.Image].Previous
	changed := false
	for id, image := range cache.Images {
		if id == current.Image || id == previous {
			continue
		}
		if image.Owned {
			if err := d.removeOwnedImage(ctx, id, image.Digest); err != nil {
				return err
			}
		}
		delete(cache.Images, id)
		changed = true
	}
	if !changed {
		return nil
	}
	return writeUpdateState(filepath.Dir(d.pending), imageCacheName, cache)
}

func (d *dockerDeployment) removeOwnedImage(ctx context.Context, id, digest string) error {
	data, err := d.request(ctx, http.MethodGet, "/images/"+url.PathEscape(digest)+"/json", nil)
	var status engineError
	if errors.As(err, &status) && status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	var image struct {
		ID      string   `json:"Id"`
		Tags    []string `json:"RepoTags"`
		Digests []string `json:"RepoDigests"`
	}
	if err := json.Unmarshal(data, &image); err != nil {
		return err
	}
	if image.ID != id {
		return errors.New("owned image identity changed during cleanup")
	}
	if len(image.Tags) != 0 || len(image.Digests) != 1 || image.Digests[0] != digest {
		return nil
	}
	filters, _ := json.Marshal(map[string][]string{"ancestor": {id}})
	data, err = d.request(ctx, http.MethodGet, "/containers/json?all=1&filters="+url.QueryEscape(string(filters)), nil)
	if err != nil {
		return err
	}
	var containers []json.RawMessage
	if err := json.Unmarshal(data, &containers); err != nil {
		return err
	}
	if containers == nil {
		return errors.New("image references response is not an array")
	}
	if len(containers) != 0 {
		return nil
	}
	// Deleting the immutable repository digest cannot unlink an operator's new
	// tag racing this check. Docker retains shared/referenced layers. noprune also
	// preserves untagged parent images outside this exact updater-owned reference.
	_, err = d.request(ctx, http.MethodDelete, "/images/"+url.PathEscape(digest)+"?force=false&noprune=true", nil)
	if errors.As(err, &status) && status == http.StatusNotFound {
		return nil
	}
	return err
}

func (d *dockerDeployment) collectImages(ctx context.Context) {
	if err := d.pruneImages(ctx); err != nil {
		slog.Warn("updater image cache cleanup deferred", "error", err)
	}
}
