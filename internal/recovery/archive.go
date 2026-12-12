package recovery

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"piped/internal/capacity"
	"piped/internal/config"
	"piped/internal/store"
)

const maxRecoveryBytes int64 = 1 << 40
const maxRecoveryFiles = 70000

// The same aggregate bounds apply to generated and received archives. Counting
// across every directory prevents creating an export that restore would reject.
type archiveWriter struct {
	*tar.Writer
	budget archiveBudget
}

func (writer *archiveWriter) WriteHeader(header *tar.Header) error {
	if err := writer.budget.accept(header); err != nil {
		return err
	}
	return writer.Writer.WriteHeader(header)
}

type Manifest struct {
	Format   int                   `json:"format"`
	Release  string                `json:"release"`
	Database store.DatabaseVersion `json:"database"`
}

// Export holds database ownership and a writer transaction through the file
// snapshot. It refuses existing destinations and publishes only complete output.
func Export(ctx context.Context, envFile, destination, release string, passphrase []byte) error {
	settings, document, err := config.LoadConfigurationDocument(envFile)
	if err != nil {
		return err
	}
	defer clear(document)
	guarded, cancel := context.WithCancel(ctx)
	defer cancel()
	if capacity.FromContext(ctx) == nil {
		ctx = capacity.WithMonitor(guarded, capacity.Watch(guarded, settings.MinimumFreeDiskMiB, filepath.Dir(destination)))
	}
	if err := validateExportDestination(destination, settings); err != nil {
		return err
	}
	version, err := store.InspectDatabaseVersion(ctx, store.Config{Driver: settings.DatabaseDriver, Path: settings.DatabasePath, DSN: settings.DatabaseDSN})
	if err != nil {
		return err
	}
	if version.Pending != 0 {
		return errors.New("export requires the matching application version; pending migrations must not be applied before a backup")
	}
	db, err := store.OpenDatabase(ctx, store.Config{Driver: settings.DatabaseDriver, Path: settings.DatabasePath, DSN: settings.DatabaseDSN})
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.VerifyVault(ctx, settings.Vault); err != nil {
		return err
	}
	temporary, err := os.MkdirTemp(filepath.Dir(destination), ".piped-export-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temporary)
	snapshot, err := os.OpenFile(filepath.Join(temporary, "database.jsonl.gz"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600) // #nosec G304 -- Fixed file in a newly created private temporary directory.
	if err != nil {
		return err
	}
	defer snapshot.Close()
	snapshotWriter := gzip.NewWriter(&capacity.Writer{Context: ctx, Directory: temporary, Output: snapshot})
	defer snapshotWriter.Close()
	return db.ExportSnapshot(ctx, &snapshotBudgetWriter{output: snapshotWriter, remaining: maxRecoveryBytes}, func() error {
		if err := snapshotWriter.Close(); err != nil {
			return err
		}
		if _, err := snapshot.Seek(0, io.SeekStart); err != nil {
			return err
		}
		info, err := snapshot.Stat()
		if err != nil {
			return err
		}
		output, err := os.CreateTemp(filepath.Dir(destination), ".piped-export-")
		if err != nil {
			return err
		}
		defer os.Remove(output.Name())
		defer output.Close()
		reader, writer := io.Pipe()
		finished := make(chan error, 1)
		go func() {
			err := writeArchive(ctx, writer, document, settings, Manifest{Format: 1, Release: release, Database: version}, snapshot, info.Size())
			_ = writer.CloseWithError(err)
			finished <- err
		}()
		err = sealArchive(ctx, &capacity.Writer{Context: ctx, Directory: filepath.Dir(destination), Output: output}, reader, passphrase)
		_ = reader.CloseWithError(err)
		archiveErr := <-finished
		if err = errors.Join(err, archiveErr); err != nil {
			return err
		}
		if err := output.Sync(); err != nil {
			return err
		}
		if err := output.Close(); err != nil {
			return err
		}
		// A hard link publishes without ever replacing an existing archive or link.
		if err := os.Link(output.Name(), destination); err != nil {
			return err
		}
		return syncDirectory(filepath.Dir(destination))
	})
}

func writeArchive(ctx context.Context, output io.Writer, document []byte, settings *config.Configuration, manifest Manifest, snapshot io.Reader, size int64) error {
	compressed := gzip.NewWriter(output)
	stream := &archiveStreamWriter{Writer: compressed, remaining: maxRecoveryBytes}
	archive := &archiveWriter{Writer: tar.NewWriter(stream)}
	err := writeArchiveContents(ctx, archive, document, settings, manifest, snapshot, size)
	return errors.Join(err, archive.Close(), compressed.Close())
}

func writeArchiveContents(ctx context.Context, archive *archiveWriter, document []byte, settings *config.Configuration, manifest Manifest, snapshot io.Reader, size int64) error {
	// The manifest contains only fixed JSON scalar fields and their slices.
	metadata, _ := json.Marshal(manifest)
	if err := writeEntry(archive, "manifest.json", int64(len(metadata)), strings.NewReader(string(metadata))); err != nil {
		return err
	}
	if err := writeEntry(archive, "database.jsonl.gz", size, snapshot); err != nil {
		return err
	}
	if err := writeEntry(archive, "configuration.env", int64(len(document)), bytes.NewReader(document)); err != nil {
		return err
	}
	if settings.PluginCAFile != "" {
		data, err := config.ReadPluginCAFile(settings.PluginCAFile)
		if err != nil {
			return err
		}
		if err := writeEntry(archive, "trusted-ca.pem", int64(len(data)), bytes.NewReader(data)); err != nil {
			return err
		}
	}
	for _, directory := range []struct{ source, prefix string }{{settings.PluginDirectory, "plugins"}, {settings.PluginDataDirectory, "plugin-data"}} {
		if directory.source == "" {
			continue
		}
		if err := archiveDirectory(ctx, archive, directory.source, directory.prefix); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(settings.DataDirectory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".piped-plugins-") && strings.HasSuffix(entry.Name(), ".json") {
			if err := archiveFile(ctx, archive, settings.DataDirectory, entry.Name(), "official/"+entry.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeEntry(archive *archiveWriter, name string, size int64, input io.Reader) error {
	if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: size, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err := io.CopyN(archive, input, size)
	return err
}

func archiveDirectory(ctx context.Context, archive *archiveWriter, directory, prefix string) error {
	root, err := os.OpenRoot(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		return archiveFile(ctx, archive, directory, name, prefix+"/"+name)
	})
}

func archiveFile(ctx context.Context, archive *archiveWriter, directory, name, archiveName string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	before, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() {
		return errors.New("recovery files must be regular files without links")
	}
	file, err := root.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) || before.Size() != after.Size() {
		return errors.New("recovery file changed while opening")
	}
	return writeEntry(archive, archiveName, before.Size(), file)
}

func syncDirectory(directory string) error {
	file, err := os.Open(directory) // #nosec G304 -- Operator-selected destination directory, never an archive member.
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}

func validMember(name string) bool {
	if !fs.ValidPath(name) || strings.Contains(name, "\\") || path.Clean(name) != name {
		return false
	}
	if name == "manifest.json" || name == "database.jsonl.gz" || name == "configuration.env" || name == "trusted-ca.pem" {
		return true
	}
	if name, official := strings.CutPrefix(name, "official/"); official {
		return !strings.Contains(name, "/") && strings.HasPrefix(name, ".piped-plugins-") && strings.HasSuffix(name, ".json")
	}
	for _, prefix := range []string{"plugins/", "plugin-data/"} {
		if strings.HasPrefix(name, prefix) && name != prefix {
			return true
		}
	}
	return false
}

func extractArchive(ctx context.Context, directory string, input io.Reader) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	compressed, err := gzip.NewReader(input)
	if err != nil {
		return ErrArchive
	}
	defer compressed.Close()
	archive := tar.NewReader(io.LimitReader(compressed, maxRecoveryBytes+1))
	budget := archiveBudget{}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ErrArchive
		}
		if err := budget.accept(header); err != nil {
			return err
		}
		if err := capacity.RequireSpace(ctx, root.Name(), uint64(header.Size)); err != nil { // #nosec G115 -- archiveBudget.accept rejects negative/oversized sizes immediately before this conversion.
			return err
		}
		if err := root.MkdirAll(path.Dir(header.Name), 0700); err != nil {
			return err
		}
		file, err := root.OpenFile(header.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, copyErr := io.CopyN(&capacity.Writer{Context: ctx, Directory: root.Name(), Output: file}, archive, header.Size)
		err = errors.Join(copyErr, file.Sync(), file.Close())
		if err != nil {
			return err
		}
	}
	// Tar has already consumed its end marker. Bounded zero padding is valid,
	// but trailing data or a second huge gzip stream must not consume disk/CPU.
	padding, err := io.ReadAll(io.LimitReader(compressed, 64*1024+1))
	if err != nil {
		return fmt.Errorf("recovery compression: %w", err)
	}
	if len(padding) > 64*1024 || strings.Trim(string(padding), "\x00") != "" {
		return ErrArchive
	}
	return nil
}

// Keep exports and their compressed spool out of live state. Otherwise a walk
// could capture its own staging files or publish encrypted bytes as runtime data.
func validateExportDestination(destination string, settings *config.Configuration) error {
	if _, err := os.Lstat(destination); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent, err := filepath.Abs(filepath.Dir(destination))
	if err != nil {
		return err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return err
	}
	for _, directory := range []string{settings.DataDirectory, settings.PluginDirectory, settings.PluginDataDirectory} {
		if directory == "" {
			continue
		}
		absolute, err := filepath.Abs(directory)
		if err != nil {
			return err
		}
		canonical, err := filepath.EvalSymlinks(absolute)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		prefix := strings.TrimSuffix(canonical, string(filepath.Separator)) + string(filepath.Separator)
		if parent == canonical || strings.HasPrefix(parent, prefix) {
			return errors.New("export destination must be outside the live data and plugin directories")
		}
	}
	return nil
}
