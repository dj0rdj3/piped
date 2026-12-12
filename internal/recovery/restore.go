package recovery

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"piped/internal/capacity"
	"piped/internal/config"
	"piped/internal/secrets"
	"piped/internal/store"
)

// Restore validates authentication, archive paths, version history, SQL and the
// deployment key in a private sibling directory. Publication is one rename into
// an absent or empty destination; an initialized installation is never replaced.
// Validation uses staged SQLite. An optional server target is always supplied
// by the operator; recovery never contacts the archived installation's DSN.
func Restore(ctx context.Context, source, envFile string, passphrase []byte, target store.Config) error {
	if !validConfigurationName(filepath.Base(envFile)) {
		return errors.New("restore configuration filename conflicts with managed installation files")
	}
	destination, err := filepath.Abs(filepath.Dir(envFile))
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(destination)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(entries) != 0 {
		return errors.New("restore requires an absent or empty installation directory")
	}
	archive, err := os.Open(source) // #nosec G304 -- Explicit operator-selected encrypted archive; its contents are authenticated before publication.
	if err != nil {
		return err
	}
	defer archive.Close()
	info, err := archive.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maxEncryptedRecoveryBytes {
		return ErrArchive
	}
	minimum, err := config.ParseMinimumFreeDiskMiB(os.Getenv("PIPED_MIN_FREE_DISK_MIB"))
	if err != nil {
		return err
	}
	guarded, cancel := context.WithCancel(ctx)
	defer cancel()
	if capacity.FromContext(ctx) == nil {
		ctx = capacity.WithMonitor(guarded, capacity.Watch(guarded, minimum, destination))
	}
	parent := filepath.Dir(destination)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".piped-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := decryptArchive(ctx, archive, stage, passphrase); err != nil {
		return err
	}
	metadata, err := os.ReadFile(filepath.Join(stage, "manifest.json")) // #nosec G304 -- Fixed file extracted with exclusive creation inside a private staging directory.
	if err != nil || len(metadata) > 64*1024 {
		return ErrArchive
	}
	var manifest Manifest
	decoder := json.NewDecoder(strings.NewReader(string(metadata)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil || manifest.Format != 1 {
		return ErrArchive
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return ErrArchive
	}
	if err := store.ValidateSnapshotVersion(manifest.Database); err != nil {
		return err
	}
	settings, err := config.LoadFileConfiguration(filepath.Join(stage, "configuration.env"))
	if err != nil {
		return err
	}
	if err := validateArchivedCA(stage, settings.PluginCAFile != ""); err != nil {
		return err
	}
	snapshotID, err := restoreSnapshot(ctx, stage, settings.Vault)
	if err != nil {
		return err
	}
	if err := relocateConfiguration(stage, filepath.Base(envFile), destination, target); err != nil {
		return err
	}
	official, err := os.ReadDir(filepath.Join(stage, "official"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range official {
		if err := os.Rename(filepath.Join(stage, "official", entry.Name()), filepath.Join(stage, entry.Name())); err != nil {
			return err
		}
	}
	for _, name := range []string{"official", "configuration.env"} {
		if err := os.Remove(filepath.Join(stage, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	// Keep authenticated source release/schema metadata for recovery diagnostics.
	if err := os.Rename(filepath.Join(stage, "manifest.json"), filepath.Join(stage, ".piped-restored.json")); err != nil {
		return err
	}
	serverRestore := target.Driver != "" && target.Driver != "sqlite"
	if !serverRestore {
		if err := os.Remove(filepath.Join(stage, "database.jsonl.gz")); err != nil {
			return err
		}
	}
	if err := syncRestoreDirectories(ctx, stage); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if serverRestore {
		return publishServerRestore(ctx, stage, destination, snapshotID, target)
	}
	if err := os.Rename(stage, destination); err != nil {
		return err
	}
	return syncDirectory(parent)
}

// Own staged database validation and its close together so all failures retain
// their cause and publication cannot begin while database handles remain open.
func restoreSnapshot(ctx context.Context, stage string, vault *secrets.Vault) (snapshotID string, resultErr error) {
	db, err := store.Open(ctx, filepath.Join(stage, "piped.db"))
	if err != nil {
		return "", err
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	snapshot, err := os.Open(filepath.Join(stage, "database.jsonl.gz")) // #nosec G304 -- Fixed validated archive member inside the private staging directory.
	if err != nil {
		return "", err
	}
	defer snapshot.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, snapshot); err != nil {
		return "", err
	}
	snapshotID = hex.EncodeToString(digest.Sum(nil))
	if _, err := snapshot.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	decodedSnapshot, err := gzip.NewReader(snapshot)
	if err != nil {
		return "", ErrArchive
	}
	importErr := db.ImportSnapshot(ctx, &snapshotBudgetReader{input: &capacity.Reader{Context: ctx, Directory: stage, Input: decodedSnapshot}, remaining: maxRecoveryBytes}, snapshotID, nil)
	importErr = errors.Join(importErr, decodedSnapshot.Close())
	if err := errors.Join(importErr, snapshot.Close()); err != nil {
		return "", err
	}
	if err := db.VerifyVault(ctx, vault); err != nil {
		return "", err
	}
	if initialized, err := db.HasUsers(ctx); err != nil || !initialized {
		return "", errors.New("recovery snapshot has no administrator")
	}
	return snapshotID, nil
}

func decryptArchive(ctx context.Context, input io.Reader, stage string, passphrase []byte) error {
	reader, writer := io.Pipe()
	finished := make(chan error, 1)
	go func() {
		err := openArchive(ctx, writer, input, passphrase)
		_ = writer.CloseWithError(err)
		finished <- err
	}()
	err := extractArchive(ctx, stage, reader)
	// Tar EOF can precede the final authenticated frame; drain through it.
	if err == nil {
		_, err = io.Copy(io.Discard, reader)
	}
	_ = reader.CloseWithError(err)
	return errors.Join(err, <-finished)
}

func relocateConfiguration(stage, name, destination string, target store.Config) error {
	data, err := os.ReadFile(filepath.Join(stage, "configuration.env")) // #nosec G304 -- Fixed authenticated configuration member, already validated by config.LoadConfiguration.
	if err != nil {
		return err
	}
	defer clear(data)
	overrides := map[string]string{
		"PIPED_DATA_DIRECTORY":        destination,
		"PIPED_DATABASE_DRIVER":       "sqlite",
		"PIPED_DATABASE_DSN":          "",
		"PIPED_DATABASE_PATH":         filepath.Join(destination, "piped.db"),
		"PIPED_PLUGIN_DIRECTORY":      filepath.Join(destination, "plugins"),
		"PIPED_PLUGIN_DATA_DIRECTORY": filepath.Join(destination, "plugin-data"),
	}
	if _, err := os.Stat(filepath.Join(stage, "trusted-ca.pem")); err == nil {
		overrides["PIPED_PLUGIN_CA_FILE"] = filepath.Join(destination, "trusted-ca.pem")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else {
		overrides["PIPED_PLUGIN_CA_FILE"] = ""
	}
	if target.Driver != "" && target.Driver != "sqlite" {
		overrides["PIPED_DATABASE_DRIVER"] = target.Driver
		overrides["PIPED_DATABASE_DSN"] = target.DSN
		overrides["PIPED_DATABASE_PATH"] = ""
	}
	for _, value := range overrides {
		if strings.ContainsAny(value, "\x00\r\n") {
			return errors.New("invalid restore destination configuration")
		}
	}
	lines := strings.Split(string(data), "\n")
	for index, line := range lines {
		setting, value, found := strings.Cut(strings.TrimSpace(line), "=")
		setting = strings.TrimSpace(setting)
		replacement, replace := overrides[setting]
		if !found || !replace {
			continue
		}
		// Explicitly disabled plugin loading/storage remains disabled after restore.
		if (setting == "PIPED_PLUGIN_DIRECTORY" || setting == "PIPED_PLUGIN_DATA_DIRECTORY") && strings.Trim(strings.TrimSpace(value), "\"'") == "" {
			replacement = ""
		}
		lines[index] = setting + "=\"" + replacement + "\""
		delete(overrides, setting)
	}
	for _, setting := range []string{"PIPED_DATA_DIRECTORY", "PIPED_DATABASE_DRIVER", "PIPED_DATABASE_DSN", "PIPED_DATABASE_PATH", "PIPED_PLUGIN_DIRECTORY", "PIPED_PLUGIN_DATA_DIRECTORY", "PIPED_PLUGIN_CA_FILE"} {
		if value, found := overrides[setting]; found {
			lines = append(lines, setting+"=\""+value+"\"")
		}
	}
	if name == "piped.db" || name == "configuration.env" || name == "manifest.json" || strings.ContainsAny(destination, "\x00\r\n") {
		return errors.New("invalid restore configuration destination")
	}
	file, err := os.OpenFile(filepath.Join(stage, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600) // #nosec G304 -- Operator-selected basename inside a private staging directory; exclusive creation rejects archive collisions.
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(file, strings.Join(lines, "\n"))
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	_, err = config.LoadFileConfiguration(filepath.Join(stage, name))
	return err
}

func validateArchivedCA(stage string, required bool) error {
	data, err := os.ReadFile(filepath.Join(stage, "trusted-ca.pem")) // #nosec G304 -- Fixed bounded member in private validated staging.
	if errors.Is(err, os.ErrNotExist) && !required {
		return nil
	}
	if err != nil {
		return err
	}
	if !required || !x509.NewCertPool().AppendCertsFromPEM(data) {
		return ErrArchive
	}
	return nil
}

func validConfigurationName(name string) bool {
	if reservedUpgradeName(name) {
		return false
	}
	for _, reserved := range []string{".", "..", "piped.db", "piped.db-wal", "piped.db-shm", "configuration.env", "manifest.json", "database.jsonl.gz", "trusted-ca.pem", restoreJournal, ".piped-restored.json", "plugins", "plugin-data", "official"} {
		if name == reserved {
			return false
		}
	}
	return true
}
