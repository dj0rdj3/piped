package plugins

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"piped/internal/capacity"
	"piped/pluginapi"
)

const (
	maxFileBytes       = 1024 * 1024 * 1024
	maxInlineFileBytes = 32 * 1024
	maxStorageBytes    = maxFileBytes
	maxStorageFiles    = 256
)

var fileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var errStorage = errors.New("plugin storage unavailable or limit exceeded")

func privateDirectory(path string) (*os.Root, error) {
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errStorage
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		_ = root.Close()
		return nil, errStorage
	}
	return root, nil
}

func (m *Manager) openStorage(e *entry) error {
	if !e.Enabled || !slices.ContainsFunc(e.Manifest.Capabilities, func(c string) bool { return c == "storage:read" || c == "storage:write" }) {
		return nil
	}
	if m.config.DataDirectory == "" {
		return errors.New("plugin storage requires PIPED_PLUGIN_DATA_DIRECTORY")
	}
	base, err := privateDirectory(m.config.DataDirectory)
	if err != nil {
		return err
	}
	defer base.Close()
	if err := base.Mkdir(e.id(), 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := base.Lstat(e.id())
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errStorage
	}
	e.storage, err = base.OpenRoot(e.id())
	if err != nil {
		return err
	}
	opened, err := e.storage.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return errStorage
	}
	if err := cleanInterruptedWrites(e.storage); err != nil {
		return err
	}
	_, _, err = storageFiles(e.storage, "")
	return err
}

func storageNames(root *os.Root) ([]string, error) {
	directory, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	names, err := directory.Readdirnames(maxStorageFiles + 2)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(names) > maxStorageFiles+1 {
		return nil, errStorage
	}
	return names, nil
}

func cleanInterruptedWrites(root *os.Root) error {
	names, err := storageNames(root)
	if err != nil {
		return err
	}
	for _, name := range names {
		if !strings.HasPrefix(name, ".piped-write-") {
			continue
		}
		if !validTemporaryName(name) {
			return errStorage
		}
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if !privateRegular(info) || info.Size() > maxFileBytes {
			return errStorage
		}
		if err := root.Remove(name); err != nil {
			return err
		}
	}
	return nil
}

// Files are a flat namespace: guests cannot create links, directories, devices,
// or file descriptors. os.Root provides traversal-resistant host operations.
func storageFiles(root *os.Root, temporary string) ([]pluginapi.FileInfo, int64, error) {
	names, err := storageNames(root)
	if err != nil {
		return nil, 0, err
	}
	files := make([]pluginapi.FileInfo, 0, len(names))
	var total int64
	for _, name := range names {
		info, err := root.Lstat(name)
		if err != nil {
			return nil, 0, err
		}
		if !privateRegular(info) || info.Size() > maxFileBytes {
			return nil, 0, errStorage
		}
		if temporary != "" && name == temporary {
			continue
		}
		if !fileName.MatchString(name) {
			return nil, 0, errStorage
		}
		total += info.Size()
		if total > maxStorageBytes {
			return nil, 0, errStorage
		}
		files = append(files, pluginapi.FileInfo{Name: name, Size: info.Size()})
	}
	if len(files) > maxStorageFiles {
		return nil, 0, errStorage
	}
	slices.SortFunc(files, func(a, b pluginapi.FileInfo) int { return strings.Compare(a.Name, b.Name) })
	return files, total, nil
}

func privateRegular(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0 && ok && stat.Nlink == 1
}

func (m *Manager) storageCall(ctx context.Context, call *invocation, method string, input json.RawMessage) (any, error) {
	root := call.entry.storage
	if root == nil {
		return nil, errStorage
	}
	// Each plugin has one active action, keeping quota checks and replacements
	// serialized. Recheck authority after admission, immediately before disk access.
	write := method == "storage.write" || method == "storage.delete" || method == "storage.open-write" || method == "storage.commit-write"
	if err := m.authorizeStorage(ctx, call, write); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch method {
	case "storage.open-read", "storage.open-write", "storage.close-read", "storage.abort-write", "storage.commit-write":
		return storageStreamControl(ctx, call, method, input)
	}
	if call.staging != nil && (method == "storage.write" || method == "storage.delete") {
		return nil, errStorage
	}
	var request struct {
		Name string `json:"name"`
		Data []byte `json:"data,omitempty"`
	}
	if method == "storage.list" {
		if err := decode(input, &struct{}{}); err != nil {
			return nil, err
		}
		files, _, err := storageFiles(root, call.stagingName())
		return files, err
	}
	if err := decode(input, &request); err != nil {
		return nil, err
	}
	if !fileName.MatchString(request.Name) || len(request.Data) > maxInlineFileBytes {
		return nil, errStorage
	}
	switch method {
	case "storage.read":
		stream, err := openStorageFile(call, request.Name, false)
		if err != nil {
			return nil, err
		}
		defer stream.close(root)
		if stream.limit > maxInlineFileBytes {
			return nil, errStorage
		}
		data := make([]byte, int(stream.limit))
		_, err = io.ReadFull(stream.file, data)
		return data, err
	case "storage.write":
		guarded := capacity.Inherit(ctx, m.ctx)
		if capacity.Check(guarded) != nil || capacity.RequireSpace(guarded, root.Name(), uint64(len(request.Data))) != nil {
			return nil, errStorage
		}
		stream, err := openStorageFile(call, request.Name, true)
		if err != nil {
			return nil, err
		}
		defer stream.close(root)
		if int64(len(request.Data)) > stream.limit {
			return nil, errStorage
		}
		_, err = stream.file.Write(request.Data)
		if err != nil {
			return nil, err
		}

		stream.position = int64(len(request.Data))
		return nil, commitFileStream(ctx, call, stream)
	case "storage.delete":
		if _, _, err := storageFiles(root, call.stagingName()); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := root.Remove(request.Name); err != nil {
			return nil, err
		}
		return nil, syncDirectory(root)
	default:
		return nil, errStorage
	}
}

func syncDirectory(root *os.Root) error {
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func validTemporaryName(name string) bool {
	suffix, ok := strings.CutPrefix(name, ".piped-write-")
	decoded, err := hex.DecodeString(suffix)
	return ok && err == nil && len(decoded) == 16
}

func temporaryFile(root *os.Root) (*os.File, string, error) {
	random := make([]byte, 16)
	// crypto/rand.Read fills the buffer or terminates on entropy failure.
	_, _ = rand.Read(random)
	name := ".piped-write-" + hex.EncodeToString(random)
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	return file, name, err
}
