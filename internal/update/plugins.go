package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
	"piped/internal/plugins"
	"piped/pluginapi"
)

// Snapshots are deployment approvals in the private data directory. Selection by
// release version makes activation and rollback follow the executable/container,
// without rewriting installed archives, .env, or plugin state during replacement.
type officialPlugins struct {
	Version  string            `json:"version"`
	Origins  map[string]string `json:"origins"`
	Packages map[string][]byte `json:"packages"`
}

func officialSnapshotName(version string) string { return ".piped-plugins-" + version + ".json" }

func readOfficialPlugins(directory, version string) (officialPlugins, error) {
	if _, err := parseVersion(version); err != nil {
		return officialPlugins{}, nil
	}
	root, err := os.OpenRoot(directory)
	if errors.Is(err, os.ErrNotExist) {
		return officialPlugins{}, nil
	}
	if err != nil {
		return officialPlugins{}, err
	}
	defer root.Close()
	info, err := root.Lstat(officialSnapshotName(version))
	if errors.Is(err, os.ErrNotExist) {
		return officialPlugins{}, nil
	}
	if err != nil {
		return officialPlugins{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 96<<20 {
		return officialPlugins{}, errors.New("official plugin snapshot must be a bounded private regular file")
	}
	file, err := root.OpenFile(officialSnapshotName(version), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return officialPlugins{}, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return officialPlugins{}, err
	}
	if !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		return officialPlugins{}, errors.New("official plugin snapshot changed while opening")
	}
	var snapshot officialPlugins
	decoder := json.NewDecoder(io.LimitReader(file, 96<<20+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&snapshot); err != nil {
		return officialPlugins{}, err
	}
	if decoder.Decode(new(any)) != io.EOF || snapshot.Version != version || len(snapshot.Packages) == 0 || len(snapshot.Packages) > 8 || len(snapshot.Origins) > 8192 {
		return officialPlugins{}, errors.New("invalid official plugin snapshot")
	}
	for id, data := range snapshot.Packages {
		p, err := plugins.Inspect(data)
		if err != nil || p.Manifest.ID != id {
			return officialPlugins{}, errors.New("invalid official plugin archive")
		}
	}
	for digest, id := range snapshot.Origins {
		decoded, err := hex.DecodeString(digest)
		if err != nil || len(decoded) != 32 || digest != strings.ToLower(digest) || snapshot.Packages[id] == nil {
			return officialPlugins{}, errors.New("invalid official plugin origin")
		}
	}
	return snapshot, nil
}

// OfficialPluginUpdates returns replacements only for exact known official
// archives. Matching an ID alone must never adopt a third-party package.
func OfficialPluginUpdates(directory, version string) (map[string][]byte, error) {
	snapshot, err := readOfficialPlugins(directory, version)
	if err != nil {
		return nil, err
	}
	replacements := make(map[string][]byte, len(snapshot.Origins))
	for digest, id := range snapshot.Origins {
		replacements[digest] = snapshot.Packages[id]
	}
	return replacements, nil
}

func prepareOfficialPlugins(ctx context.Context, client *http.Client, directory, current, candidate string) error {
	if _, err := readOfficialPlugins(directory, candidate); err != nil {
		return err
	}
	previous, err := readOfficialPlugins(directory, current)
	if err != nil {
		return err
	}
	if previous.Packages == nil {
		previous.Packages, err = downloadOfficialPlugins(ctx, client, current)
		if err != nil {
			return err
		}
	}
	packages, err := downloadOfficialPlugins(ctx, client, candidate)
	if err != nil {
		return err
	}
	snapshot := officialPlugins{Version: candidate, Packages: packages, Origins: map[string]string{}}
	for digest, id := range previous.Origins {
		if packages[id] != nil {
			snapshot.Origins[digest] = id
		}
	}
	for id, data := range previous.Packages {
		if packages[id] != nil {
			digest := sha256.Sum256(data)
			snapshot.Origins[hex.EncodeToString(digest[:])] = id
		}
	}
	if len(snapshot.Origins) > 8192 {
		return errors.New("official plugin approval history exceeds its limit; reinstall current official archives manually")
	}
	data, _ := json.Marshal(snapshot) // String keys and byte slices always encode as JSON.
	path := filepath.Join(directory, officialSnapshotName(candidate))
	staged := path + ".next"
	if err := os.Remove(staged); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := writeExclusive(staged, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(staged, path); err != nil {
		return err
	}
	return syncDirectory(directory)
}

func downloadOfficialPlugins(ctx context.Context, client *http.Client, version string) (map[string][]byte, error) {
	data, err := verifiedAsset(ctx, client, version, "piped-plugins.tar.gz", 64<<20)
	if err != nil {
		return nil, err
	}
	return inspectOfficialBundle(data)
}

// A failed candidate is never a rollback source. Remove only its validated,
// fixed private snapshot; leave current, historical and malformed files alone.
func discardOfficialCandidate(directory, current, candidate string) error {
	installed, currentErr := parseVersion(current)
	offered, candidateErr := parseVersion(candidate)
	if currentErr != nil || candidateErr != nil || !newer(offered, installed) {
		return nil
	}
	snapshot, err := readOfficialPlugins(directory, candidate)
	if err != nil {
		return err
	}
	if snapshot.Packages == nil {
		return nil
	}
	return os.Remove(filepath.Join(directory, officialSnapshotName(candidate)))
}

func cleanOfficialCandidate(directory, current, candidate string) {
	if err := discardOfficialCandidate(directory, current, candidate); err != nil {
		slog.Warn("failed candidate plugin snapshot cleanup deferred", "error", err)
	}
}

func pruneOfficialPlugins(directory, previous, current string) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		version := strings.TrimSuffix(strings.TrimPrefix(entry.Name(), ".piped-plugins-"), ".json")
		if _, err := parseVersion(version); err != nil || entry.Name() != officialSnapshotName(version) || version == previous || version == current || !entry.Type().IsRegular() {
			continue
		}
		if err := root.Remove(entry.Name()); err != nil {
			return err
		}
	}
	return nil
}

func inspectOfficialBundle(data []byte) (map[string][]byte, error) {
	compressed, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer compressed.Close()
	expanded, err := io.ReadAll(io.LimitReader(compressed, 65<<20+1))
	if err != nil || len(expanded) > 65<<20 {
		return nil, errors.New("invalid or oversized official plugin bundle")
	}
	archive := tar.NewReader(bytes.NewReader(expanded))
	files := map[string][]byte{}
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if header.Typeflag == tar.TypeDir && header.Name == "piped-plugins/" {
			continue
		}
		name, ok := strings.CutPrefix(header.Name, "piped-plugins/")
		if !ok || strings.ContainsAny(name, "/\\") || header.Typeflag != tar.TypeReg || header.Size > 8<<20 || files[name] != nil || len(files) >= 10 || name != "SHA256SUMS" && name != "APPROVALS" && !strings.HasSuffix(name, ".piped-plugin") {
			return nil, errors.New("unexpected official plugin bundle entry")
		}
		if (name == "APPROVALS" || name == "SHA256SUMS") && header.Size > 64<<10 {
			return nil, errors.New("official plugin metadata exceeds its limit")
		}
		contents, err := io.ReadAll(archive)
		if err != nil {
			return nil, err
		}
		files[name] = contents
	}
	approvals, err := pluginapi.ParseApprovals(strings.Join(strings.Fields(string(files["APPROVALS"])), ","))
	if err != nil || len(approvals) == 0 || len(files) != len(approvals)+2 {
		return nil, errors.New("invalid official plugin bundle approvals")
	}
	checksums := map[string]string{}
	for line := range strings.Lines(string(files["SHA256SUMS"])) {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, errors.New("invalid official plugin checksums")
		}
		name := strings.TrimPrefix(fields[1], "./")
		if files[name] == nil || checksums[name] != "" {
			return nil, errors.New("unexpected official plugin checksum")
		}
		checksums[name] = fields[0]
	}
	if len(checksums) != len(approvals) {
		return nil, errors.New("missing official plugin checksum")
	}
	packages := map[string][]byte{}
	for id, digest := range approvals {
		data := files[id+".piped-plugin"]
		p, err := plugins.Inspect(data)
		if err != nil || p.Manifest.ID != id || p.SHA256 != digest || checksums[id+".piped-plugin"] != digest {
			return nil, errors.New("official plugin fingerprint mismatch")
		}
		packages[id] = data
	}
	return packages, nil
}
