package update

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const composeOverrideName = "compose.override.yaml"
const composeUpdaterService = "piped-updater"

type composeImage struct {
	Image string `json:"image"`
}

type composeMarker struct {
	Format  int    `json:"format"`
	Project string `json:"project"`
}

// JSON is also valid Compose YAML. Only this generated image override is written;
// the operator's base manifest and interpolation file are never rewritten.
type composeOverride struct {
	Marker   composeMarker           `json:"x-piped-update"`
	Services map[string]composeImage `json:"services"`
}

type composeChange struct {
	Project  string `json:"project"`
	Service  string `json:"service"`
	Before   []byte `json:"before"`
	After    []byte `json:"after"`
	Rollback []byte `json:"rollback"`
}

func composeRoot(directory string) (*os.Root, error) {
	if !filepath.IsAbs(directory) {
		return nil, errors.New("Compose directory must be an absolute path")
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return nil, errors.New("Compose directory must be a real directory without group or other write access")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	base, err := root.Lstat("compose.yaml")
	if err != nil || !base.Mode().IsRegular() || base.Mode().Perm()&0022 != 0 {
		_ = root.Close() // Root.Close returns nil on the supported Unix platforms; no writes are pending.
		return nil, errors.New("Compose project must contain a regular compose.yaml without group or other write access")
	}
	return root, nil
}

func readComposeOverride(root *os.Root) ([]byte, error) {
	info, err := root.Lstat(composeOverrideName)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return nil, errors.New("Compose image override must be a private regular file of at most 4096 bytes")
	}
	file, err := root.Open(composeOverrideName)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		return nil, errors.New("Compose image override changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil {
		return nil, err
	}
	if len(data) > 4096 {
		return nil, errors.New("Compose image override is too large")
	}
	return data, nil
}

func (change *composeChange) document(image string) []byte {
	return change.documentImages(image, image)
}

func (change *composeChange) documentImages(image, helper string) []byte {
	document := composeOverride{Marker: composeMarker{Format: 1, Project: change.Project}, Services: map[string]composeImage{
		change.Service: {Image: image}, composeUpdaterService: {Image: helper},
	}}
	// Fixed structs and maps containing strings always encode successfully.
	data, _ := json.MarshalIndent(document, "", "  ")
	return append(data, '\n')
}

func officialImageDigest(value string) bool {
	prefix := imageRepository + "@sha256:"
	return strings.HasPrefix(value, prefix) && containerIDPattern.MatchString(strings.TrimPrefix(value, prefix))
}

func (change *composeChange) validateDocument(data []byte) error {
	var document composeOverride
	if err := json.Unmarshal(data, &document); err != nil {
		return errors.New("Compose override is not an updater-managed image pin")
	}
	image := document.Services[change.Service].Image
	// Exact canonical bytes reject extra settings, duplicate keys and a different
	// project's override instead of silently replacing operator configuration.
	if !officialImageDigest(image) || !officialImageDigest(document.Services[composeUpdaterService].Image) || !bytes.Equal(data, change.documentImages(image, document.Services[composeUpdaterService].Image)) {
		return errors.New("Compose override is not an updater-managed image pin for this project")
	}
	return nil
}

func (d *dockerDeployment) composeIdentity(info containerInfo) (*composeChange, error) {
	var labels map[string]string
	if err := json.Unmarshal(info.Config["Labels"], &labels); err != nil {
		return nil, err
	}
	project := labels["com.docker.compose.project"]
	if d.composeDirectory == "" {
		if project != "" {
			return nil, errors.New("Compose containers require updater --compose-directory")
		}
		return nil, nil
	}
	service := labels["com.docker.compose.service"]
	if !containerNamePattern.MatchString(project) || !containerNamePattern.MatchString(service) || service == composeUpdaterService || labels["com.docker.compose.container-number"] != "1" || !strings.EqualFold(labels["com.docker.compose.oneoff"], "false") {
		return nil, errors.New("Compose updates require one persistent application service")
	}
	directory := filepath.Clean(d.composeDirectory)
	if labels["com.docker.compose.project.working_dir"] != directory || labels["io.piped.compose.updates"] != "true" {
		return nil, errors.New("Compose project directory or update opt-in does not match the application")
	}
	base := filepath.Join(directory, "compose.yaml")
	files := labels["com.docker.compose.project.config_files"]
	if files != base && files != base+","+filepath.Join(directory, composeOverrideName) {
		return nil, errors.New("Compose updates require compose.yaml and the automatic compose.override.yaml")
	}
	state := filepath.Dir(d.pending)
	if !filepath.IsAbs(state) {
		return nil, errors.New("Compose recovery directory must use an absolute host path")
	}
	for _, mount := range info.Mounts {
		if mount.Type != "bind" {
			continue
		}
		for _, managed := range []string{directory, state} {
			relative, err := filepath.Rel(filepath.Clean(mount.Source), managed)
			if err != nil || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
				return nil, errors.New("Compose project and updater recovery files must not be mounted into the application")
			}
		}
	}
	return &composeChange{Project: project, Service: service}, nil
}

func (d *dockerDeployment) imageDigest(ctx context.Context, image string) (string, error) {
	if !strings.HasPrefix(image, "sha256:") || !containerIDPattern.MatchString(strings.TrimPrefix(image, "sha256:")) {
		return "", errors.New("invalid installed Docker image identity")
	}
	data, err := d.request(ctx, http.MethodGet, "/images/"+url.PathEscape(image)+"/json", nil)
	if err != nil {
		return "", err
	}
	var inspected struct {
		ID          string   `json:"Id"`
		RepoDigests []string `json:"RepoDigests"`
	}
	if err := json.Unmarshal(data, &inspected); err != nil {
		return "", err
	}
	if inspected.ID != image {
		return "", errors.New("Docker image identity changed during inspection")
	}
	for _, digest := range inspected.RepoDigests {
		if officialImageDigest(digest) {
			return digest, nil
		}
	}
	return "", errors.New("Compose updates require an official registry image digest")
}

func (d *dockerDeployment) prepareCompose(ctx context.Context, old containerInfo) error {
	change, err := d.composeIdentity(old)
	if err != nil || change == nil {
		return err
	}
	root, err := composeRoot(d.composeDirectory)
	if err != nil {
		return err
	}
	defer root.Close()
	change.Before, err = readComposeOverride(root)
	if err != nil {
		return err
	}
	if change.Before != nil {
		if err := change.validateDocument(change.Before); err != nil {
			return err
		}
	}
	digest, err := d.imageDigest(ctx, old.Image)
	if err != nil {
		return err
	}
	helperDigest := digest
	if d.journal.Companion != nil {
		helperDigest, err = d.imageDigest(ctx, d.journal.Companion.OldImage)
		if err != nil {
			return err
		}
	}
	change.Rollback = change.documentImages(digest, helperDigest)
	var previous composeOverride
	if change.Before != nil {
		_ = json.Unmarshal(change.Before, &previous)
	}
	if change.Before != nil && previous.Services[change.Service].Image != digest {
		return errors.New("Compose's desired image differs from the running application; reconcile it before updating")
	}
	d.journal.Compose = change
	return nil
}

func (d *dockerDeployment) validateComposeRecovery() error {
	change := d.journal.Compose
	if (change == nil) != (d.composeDirectory == "") {
		return errors.New("Compose recovery requires the original updater Compose configuration")
	}
	if change == nil {
		return nil
	}
	if !containerNamePattern.MatchString(change.Project) || !containerNamePattern.MatchString(change.Service) || change.Service == composeUpdaterService {
		return errors.New("invalid Compose recovery identity")
	}
	for _, data := range [][]byte{change.Rollback, change.Before, change.After} {
		if len(data) > 4096 {
			return errors.New("Compose recovery pin is too large")
		}
		if data != nil {
			if err := change.validateDocument(data); err != nil {
				return err
			}
		}
	}
	if change.Rollback == nil {
		return errors.New("Compose recovery is missing its previous image")
	}
	return nil
}

func syncRoot(root *os.Root) error {
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func atomicState(root *os.Root, name string, data []byte) error {
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)
	temporary := ".piped-update-" + hex.EncodeToString(nonce)
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temporary)
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := root.Rename(temporary, name); err != nil {
		return err
	}
	return syncRoot(root)
}

func (d *dockerDeployment) composeState(target []byte, write, rollback bool) error {
	change := d.journal.Compose
	if change == nil {
		return nil
	}
	root, err := composeRoot(d.composeDirectory)
	if err != nil {
		return err
	}
	defer root.Close()
	current, err := readComposeOverride(root)
	if err != nil {
		return err
	}
	if bytes.Equal(current, target) {
		return syncRoot(root)
	}
	allowed := bytes.Equal(current, change.Before)
	if rollback {
		allowed = allowed || bytes.Equal(current, change.After)
	}
	if !write || !allowed {
		return errors.New("Compose image override changed; refusing to overwrite operator configuration")
	}
	return atomicState(root, composeOverrideName, target)
}

func (d *dockerDeployment) saveJournal() error {
	// The record contains only fixed structs, strings and decoded RawMessages.
	data, _ := json.Marshal(d.journal)
	root, err := os.OpenRoot(filepath.Dir(d.pending))
	if err != nil {
		return err
	}
	defer root.Close()
	return atomicState(root, filepath.Base(d.pending), data)
}
