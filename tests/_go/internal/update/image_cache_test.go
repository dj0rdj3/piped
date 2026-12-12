package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func cacheIdentity(digit string) string { return "sha256:" + strings.Repeat(digit, 64) }
func cacheDigest(digit string) string {
	return imageRepository + "@sha256:" + strings.Repeat(digit, 64)
}

func imageCacheFixture(t *testing.T, handle func(*http.Request) (int, string)) *dockerDeployment {
	t.Helper()
	return &dockerDeployment{name: "piped", pending: filepath.Join(privateDirectory(t), "update.json"), client: &http.Client{Transport: transportFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host != "docker" || request.URL.Scheme != "http" {
			t.Errorf("unexpected engine authority %s", request.URL)
		}
		status, body := handle(request)
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})}}
}

func saveCacheFixture(t *testing.T, target *dockerDeployment, cache imageCache) {
	t.Helper()
	if err := writeUpdateState(filepath.Dir(target.pending), imageCacheName, cache); err != nil {
		t.Fatal(err)
	}
}

func TestImageCacheOwnsOnlyNewlyPulledIdentitiesAndKeepsCurrentAndPrevious(t *testing.T) {
	current := cacheIdentity("4")
	deleted := []string{}
	target := imageCacheFixture(t, func(request *http.Request) (int, string) {
		switch {
		case request.URL.Path == "/containers/piped/json":
			return 200, encodeFixture(t, map[string]string{"Id": newContainerID, "Image": current})
		case request.URL.Path == "/images/json":
			return 200, encodeFixture(t, []map[string]string{{"Id": cacheIdentity("1")}})
		case request.Method == http.MethodGet && strings.HasPrefix(request.URL.Path, "/images/"):
			digest := strings.TrimSuffix(strings.TrimPrefix(request.URL.Path, "/images/"), "/json")
			if digest != cacheDigest("2") {
				t.Errorf("current, previous or pre-existing image inspected for deletion: %s", digest)
			}
			return 200, encodeFixture(t, map[string]any{"Id": cacheIdentity("2"), "RepoTags": []string{}, "RepoDigests": []string{digest}})
		case request.URL.Path == "/containers/json":
			if request.URL.Query().Get("all") != "1" {
				t.Error("stopped image references were ignored")
			}
			var filters map[string][]string
			if err := json.Unmarshal([]byte(request.URL.Query().Get("filters")), &filters); err != nil {
				t.Error(err)
			}
			if !reflect.DeepEqual(filters, map[string][]string{"ancestor": {cacheIdentity("2")}}) {
				t.Error("image reference filter widened", filters)
			}
			return 200, "[]"
		case request.Method == http.MethodDelete:
			if request.URL.Query().Get("force") != "false" || request.URL.Query().Get("noprune") != "true" {
				t.Error("image deletion could prune unrelated parents or force removal")
			}
			deleted = append(deleted, request.URL.Path)
			return 200, "[]"
		default:
			t.Errorf("unexpected image-cache operation %s %s", request.Method, request.URL.Path)
			return 500, "unexpected"
		}
	})
	inventory := target.imageInventory(context.Background())
	for index, digit := range []string{"2", "3", "4"} {
		target.old.Image = cacheIdentity(strconv.Itoa(index + 1))
		target.image = cacheIdentity(digit)
		if err := target.rememberImage(Release{Version: fmt.Sprintf("v1.0.%d", index+1)}, cacheDigest(digit), inventory); err != nil {
			t.Fatal(err)
		}
	}
	cache, err := target.readImageCache()
	if err != nil || !cache.Images[cacheIdentity("2")].Owned {
		t.Fatal("new identity did not enter updater ownership", err)
	}
	if err := target.pruneImages(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(deleted, []string{"/images/" + cacheDigest("2")}) {
		t.Fatal("cleanup affected the wrong image reference", deleted)
	}
	cache, err = target.readImageCache()
	if err != nil || len(cache.Images) != 2 || cache.Images[current].Previous != cacheIdentity("3") {
		t.Fatal("current/previous retention changed", cache, err)
	}
	if err := target.pruneImages(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A later attempt seeing an owned image in the daemon must retain its original
	// ownership evidence; a pre-existing image is never promoted into ownership.
	target.old.Image = cacheIdentity("3")
	target.image = current
	if err := target.rememberImage(Release{Version: "v1.0.3"}, cacheDigest("4"), map[string]bool{current: true}); err != nil {
		t.Fatal(err)
	}
	target.image = cacheIdentity("5")
	if err := target.rememberImage(Release{Version: "v1.0.4"}, cacheDigest("5"), map[string]bool{target.image: true}); err != nil {
		t.Fatal(err)
	}
	cache, err = target.readImageCache()
	if err != nil || cache.Images[target.image].Owned {
		t.Fatal("operator cache adopted as updater-owned", err)
	}
}

func TestImageCleanupRetiresSharedReferencesWithoutDeletingThem(t *testing.T) {
	for _, mode := range []string{"operator tag", "other digest", "container reference", "already absent", "delete raced disappearance", "unowned", "pending update"} {
		t.Run(mode, func(t *testing.T) {
			deletes := 0
			requests := 0
			target := imageCacheFixture(t, func(request *http.Request) (int, string) {
				requests++
				if request.URL.Path == "/containers/piped/json" {
					return 200, encodeFixture(t, map[string]string{"Id": newContainerID, "Image": cacheIdentity("4")})
				}
				if request.URL.Path == "/containers/json" {
					if mode == "container reference" {
						return 200, `[{"Id":"operator-owned"}]`
					}
					return 200, "[]"
				}
				if request.Method == http.MethodDelete {
					deletes++
					if mode == "delete raced disappearance" {
						return 404, "gone"
					}
					return 200, "[]"
				}
				if mode == "already absent" {
					return 404, "gone"
				}
				tags := []string{}
				digests := []string{cacheDigest("2")}
				if mode == "operator tag" {
					tags = []string{"operator/keep:latest"}
				}
				if mode == "other digest" {
					digests = append(digests, "operator.invalid/keep@sha256:"+strings.Repeat("a", 64))
				}
				return 200, encodeFixture(t, map[string]any{"Id": cacheIdentity("2"), "RepoTags": tags, "RepoDigests": digests})
			})
			saveCacheFixture(t, target, imageCache{Format: 1, Images: map[string]cachedImage{cacheIdentity("2"): {Digest: cacheDigest("2"), Version: "v1.0.1", Previous: cacheIdentity("1"), Owned: mode != "unowned"}}})
			if mode == "pending update" {
				if err := os.WriteFile(target.pending, []byte("retained recovery journal"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := target.pruneImages(context.Background()); err != nil {
				t.Fatal(err)
			}
			if mode == "pending update" {
				if requests != 0 {
					t.Fatal("cleanup crossed a pending recovery journal")
				}
				return
			}
			expected := 0
			if mode == "delete raced disappearance" {
				expected = 1
			}
			if deletes != expected {
				t.Fatal("shared/pre-existing cache was deleted", mode, deletes)
			}
			cache, err := target.readImageCache()
			if err != nil || len(cache.Images) != 0 {
				t.Fatal("shared cache remained eligible for future deletion", cache, err)
			}
		})
	}
}

func TestImageCacheRejectsMalformedOrUnrelatedState(t *testing.T) {
	for _, mode := range []string{"JSON", "format", "nil map", "too many", "image ID", "previous ID", "self previous", "digest", "version"} {
		t.Run(mode, func(t *testing.T) {
			target := imageCacheFixture(t, func(*http.Request) (int, string) { t.Error("invalid state reached Docker"); return 500, "unexpected" })
			image := cachedImage{Digest: cacheDigest("2"), Version: "v1.0.1", Previous: cacheIdentity("1"), Owned: true}
			cache := imageCache{Format: 1, Images: map[string]cachedImage{cacheIdentity("2"): image}}
			switch mode {
			case "JSON":
				if err := os.WriteFile(filepath.Join(filepath.Dir(target.pending), imageCacheName), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "format":
				cache.Format = 2
			case "nil map":
				cache.Images = nil
			case "too many":
				for index := range 65 {
					cache.Images["sha256:"+fmt.Sprintf("%064x", index+100)] = image
				}
			case "image ID":
				delete(cache.Images, cacheIdentity("2"))
				cache.Images["../../operator"] = image
			case "previous ID":
				image.Previous = "../../operator"
				cache.Images[cacheIdentity("2")] = image
			case "self previous":
				image.Previous = cacheIdentity("2")
				cache.Images[cacheIdentity("2")] = image
			case "digest":
				image.Digest = "operator.invalid/keep:tag"
				cache.Images[cacheIdentity("2")] = image
			case "version":
				image.Version = "development"
				cache.Images[cacheIdentity("2")] = image
			}
			if mode != "JSON" {
				saveCacheFixture(t, target, cache)
			}
			if _, err := target.readImageCache(); err == nil {
				t.Fatal("invalid image cache accepted", mode)
			}
			if err := target.rememberImage(Release{Version: "v1.0.1"}, cacheDigest("2"), map[string]bool{}); err == nil {
				t.Fatal("invalid state was overwritten")
			}
			if err := target.pruneImages(context.Background()); err == nil {
				t.Fatal("invalid state reached cleanup")
			}
		})
	}
}

func TestImageOwnershipRequiresACompleteSuccessfulInventory(t *testing.T) {
	for _, mode := range []string{"unavailable", "malformed", "oversized inventory", "invalid identity", "null", "empty"} {
		t.Run(mode, func(t *testing.T) {
			target := imageCacheFixture(t, func(request *http.Request) (int, string) {
				if request.URL.Path != "/images/json" || request.URL.Query().Get("all") != "1" {
					t.Error("inventory was not complete")
				}
				switch mode {
				case "unavailable":
					return 503, "unavailable"
				case "null":
					return 200, "null"
				case "malformed":
					return 200, "{"
				case "oversized inventory":
					images := make([]map[string]string, 16385)
					for index := range images {
						images[index] = map[string]string{"Id": cacheIdentity("1")}
					}
					return 200, encodeFixture(t, images)
				case "invalid identity":
					return 200, `[{"Id":"mutable:tag"}]`
				default:
					return 200, "[]"
				}
			})
			inventory := target.imageInventory(context.Background())
			if mode != "empty" && inventory != nil {
				t.Fatal("incomplete inventory granted image ownership")
			}
			if mode == "empty" && inventory == nil {
				t.Fatal("known empty inventory was lost")
			}
			target.old.Image = cacheIdentity("1")
			target.image = cacheIdentity("2")
			if err := target.rememberImage(Release{Version: "v1.0.1"}, cacheDigest("2"), inventory); err != nil {
				t.Fatal(err)
			}
			cache, err := target.readImageCache()
			if err != nil || cache.Images[target.image].Owned != (mode == "empty") {
				t.Fatal("failed inventory adopted operator images", err)
			}
		})
	}
}

func TestImageCleanupFailsClosedOnEngineAndFilesystemFaults(t *testing.T) {
	for _, mode := range []string{"pending inaccessible", "current unavailable", "invalid current", "inspect unavailable", "inspect JSON", "identity mismatch", "references unavailable", "references JSON", "references null", "delete conflict", "persist failure", "empty cache"} {
		t.Run(mode, func(t *testing.T) {
			deletes := 0
			var persistPath string
			persistReached := false
			target := imageCacheFixture(t, func(request *http.Request) (int, string) {
				if request.URL.Path == "/containers/piped/json" {
					if mode == "current unavailable" {
						return 503, "unavailable"
					}
					id := cacheIdentity("4")
					if mode == "invalid current" {
						id = "mutable:tag"
					}
					return 200, encodeFixture(t, map[string]string{"Id": newContainerID, "Image": id})
				}
				if request.URL.Path == "/containers/json" {
					if mode == "references unavailable" {
						return 503, "unavailable"
					}
					if mode == "references null" {
						return 200, "null"
					}
					if mode == "references JSON" {
						return 200, "{"
					}
					return 200, "[]"
				}
				if request.Method == http.MethodDelete {
					deletes++
					if mode == "persist failure" {
						if err := os.Remove(persistPath); err != nil {
							t.Error(err)
						}
						if err := os.Mkdir(persistPath, 0700); err != nil {
							t.Error(err)
						}
						persistReached = true
					}
					if mode == "delete conflict" {
						return 409, "new operator reference"
					}
					return 200, "[]"
				}
				if mode == "inspect unavailable" {
					return 503, "unavailable"
				}
				if mode == "inspect JSON" {
					return 200, "{"
				}
				id := cacheIdentity("2")
				if mode == "identity mismatch" {
					id = cacheIdentity("3")
				}
				return 200, encodeFixture(t, map[string]any{"Id": id, "RepoTags": []string{}, "RepoDigests": []string{cacheDigest("2")}})
			})
			cache := imageCache{Format: 1, Images: map[string]cachedImage{cacheIdentity("2"): {Digest: cacheDigest("2"), Version: "v1.0.1", Previous: cacheIdentity("1"), Owned: true}}}
			if mode != "empty cache" {
				saveCacheFixture(t, target, cache)
			}
			if mode == "pending inaccessible" {
				target.pending = filepath.Join(filepath.Dir(target.pending), "\x00")
			}
			persistPath = filepath.Join(filepath.Dir(target.pending), imageCacheName)
			err := target.pruneImages(context.Background())
			if mode == "empty cache" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("cleanup ignored a failure", mode)
			}
			if mode == "persist failure" && !persistReached {
				t.Fatal("durable cache rewrite fault was not reached")
			}
			if mode != "delete conflict" && mode != "persist failure" && deletes != 0 {
				t.Fatal("failed verification deleted an image", mode)
			}
			target.collectImages(context.Background())
		})
	}
}

func TestRememberedImageMetadataIsBoundedAndValidBeforePersistence(t *testing.T) {
	target := imageCacheFixture(t, func(*http.Request) (int, string) { return 500, "not used" })
	for _, mode := range []string{"old ID", "candidate ID", "same image", "version", "digest", "bound"} {
		t.Run(mode, func(t *testing.T) {
			target.old.Image = cacheIdentity("1")
			target.image = cacheIdentity("2")
			release := Release{Version: "v1.0.1"}
			digest := cacheDigest("2")
			switch mode {
			case "old ID":
				target.old.Image = "invalid"
			case "candidate ID":
				target.image = "invalid"
			case "same image":
				target.image = target.old.Image
			case "version":
				release.Version = "development"
			case "digest":
				digest = "operator.invalid/image:tag"
			case "bound":
				cache := imageCache{Format: 1, Images: map[string]cachedImage{}}
				for index := range 64 {
					cache.Images["sha256:"+fmt.Sprintf("%064x", index+100)] = cachedImage{Digest: cacheDigest("a"), Version: "v1.0.0", Previous: cacheIdentity("f")}
				}
				saveCacheFixture(t, target, cache)
			}
			if err := target.rememberImage(release, digest, map[string]bool{}); err == nil {
				t.Fatal("invalid cache metadata persisted", mode)
			}
			os.Remove(filepath.Join(filepath.Dir(target.pending), imageCacheName))
		})
	}
	target.old.Image = cacheIdentity("1")
	target.image = cacheIdentity("2")
	if err := target.rememberImage(Release{Version: "v1.0.1"}, cacheDigest("2"), map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	target.old.Image = cacheIdentity("3")
	if err := target.rememberImage(Release{Version: "v1.0.2"}, cacheDigest("2"), map[string]bool{target.image: true}); err != nil {
		t.Fatal(err)
	}
	cache, err := target.readImageCache()
	if err != nil || !cache.Images[target.image].Owned || cache.Images[target.image].Previous != target.old.Image {
		t.Fatal("owned evidence was lost after a repeated attempt", err)
	}
}
