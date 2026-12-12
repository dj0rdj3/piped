package recovery

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/auth"
	"piped/internal/config"
	"piped/internal/hosts"
	"piped/internal/store"
	"piped/tests/testdatabase"
)

func installation(t *testing.T) (string, string) {
	t.Helper()
	driver, dsn := testdatabase.Settings(t)
	return installationDatabase(t, driver, dsn)
}

func installationDatabase(t *testing.T, driver, dsn string) (string, string) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	env := filepath.Join(directory, ".env")
	if err := config.GenerateEnv(env); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("/var/lib/piped"), []byte(directory))
	data = bytes.ReplaceAll(data, []byte("PIPED_DATABASE_DRIVER=sqlite\n"), []byte("PIPED_DATABASE_DRIVER="+driver+"\n"))
	data = bytes.ReplaceAll(data, []byte("PIPED_DATABASE_DSN=\n"), []byte("PIPED_DATABASE_DSN="+dsn+"\n"))
	if err := os.WriteFile(env, data, 0600); err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadConfiguration(env)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenDatabase(context.Background(), store.Config{Driver: settings.DatabaseDriver, Path: settings.DatabasePath, DSN: settings.DatabaseDSN})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := auth.New(db)
	if _, err := service.InitAdmin(context.Background(), "admin", "original admin password"); err != nil {
		t.Fatal(err)
	}
	_, token, err := service.Login(context.Background(), "admin", "original admin password")
	if err != nil {
		t.Fatal(err)
	}
	actor, err := service.Resolve(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	hostService, err := hosts.New(context.Background(), db, settings.Vault)
	if err != nil {
		t.Fatal(err)
	}
	secret := "original ssh password"
	host, err := hostService.Save(context.Background(), actor, "", hosts.Input{Name: "server", Address: "192.0.2.10", Port: 22, Username: "root", Password: &secret})
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"plugins/example.piped-plugin": "approved archive bytes", "plugin-data/config-one/state": "private plugin data", ".piped-plugins-v1.0.0-beta5.json": "official snapshot bytes"} {
		target := filepath.Join(directory, name)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return env, host.ID
}

func TestCompleteInstallationExportRestoreKeepsSecretsFilesIDsAndLogin(t *testing.T) {
	ctx := context.Background()
	env, hostID := installation(t)
	archive := filepath.Join(t.TempDir(), "installation.piped-backup")
	password := []byte("separate recovery passphrase")
	if err := Export(ctx, env, archive, "v1.0.0-beta5", password); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(archive)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("archive permissions", err)
	}
	restoredEnv := filepath.Join(t.TempDir(), "restored", ".env")
	if err := Restore(ctx, archive, restoredEnv, password, store.Config{Driver: "sqlite"}); err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadConfiguration(restoredEnv)
	if err != nil {
		t.Fatal(err)
	}
	if settings.DatabasePath != filepath.Join(filepath.Dir(restoredEnv), "piped.db") {
		t.Fatal("database not relocated")
	}
	db, err := store.Open(ctx, settings.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.VerifyVault(ctx, settings.Vault); err != nil {
		t.Fatal("encryption key/data mismatch", err)
	}
	service := auth.New(db)
	_, token, err := service.Login(ctx, "admin", "original admin password")
	if err != nil {
		t.Fatal("restored account cannot log in", err)
	}
	actor, err := service.Resolve(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	records, err := db.Hosts(ctx, actor)
	if err != nil || len(records) != 1 || records[0].ID != hostID || !records[0].HasPassword {
		t.Fatal("restored host changed", records, err)
	}
	for name, value := range map[string]string{"plugins/example.piped-plugin": "approved archive bytes", "plugin-data/config-one/state": "private plugin data", ".piped-plugins-v1.0.0-beta5.json": "official snapshot bytes"} {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(restoredEnv), name))
		if err != nil || string(data) != value {
			t.Fatal("restored file changed", name, err)
		}
	}
	if err := Restore(ctx, archive, restoredEnv, password, store.Config{}); err == nil {
		t.Fatal("overwrote initialized installation")
	}
	if err := Export(ctx, env, archive, "v1.0.0-beta5", password); err == nil {
		t.Fatal("overwrote existing export")
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	damaged := filepath.Join(t.TempDir(), "damaged")
	if err := os.WriteFile(damaged, data, 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "no-publication", ".env")
	if err := Restore(ctx, damaged, target, password, store.Config{}); err == nil {
		t.Fatal("tampered archive restored")
	}
	if _, err := os.Stat(filepath.Dir(target)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed authentication published files", err)
	}
	ownerSettings, err := config.LoadConfiguration(env)
	if err != nil {
		t.Fatal(err)
	}
	ownerDB, err := store.OpenDatabase(ctx, store.Config{Driver: ownerSettings.DatabaseDriver, Path: ownerSettings.DatabasePath, DSN: ownerSettings.DatabaseDSN})
	if err != nil {
		t.Fatal(err)
	}
	defer ownerDB.Close()
	owner, err := ownerDB.AcquireExecutionOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := Export(ctx, env, filepath.Join(t.TempDir(), "live"), "v1.0.0-beta5", password); !errors.Is(err, store.ErrExecutionOwned) {
		t.Fatal("export ignored running server", err)
	}
}

func TestArchiveExtractionRejectsTraversalLinksDuplicatesAndUnexpectedFiles(t *testing.T) {
	for _, name := range []string{"../.env", "/etc/passwd", "plugins/../../escape", "plugins\\escape", "unrelated", "plugins/../escape", "official/.env", "official/nested/.piped-plugins-v1.json", "official/.piped-restore-pending"} {
		if validMember(name) {
			t.Fatal("unsafe name", name)
		}
	}
	for _, fixture := range []struct {
		name      string
		kind      byte
		duplicate bool
	}{{"../escape", tar.TypeReg, false}, {"plugins/link", tar.TypeSymlink, false}, {"manifest.json", tar.TypeReg, true}, {"unexpected", tar.TypeReg, false}, {"official/.env", tar.TypeReg, false}, {"official/nested/.piped-plugins-v1.json", tar.TypeReg, false}} {
		var compressed bytes.Buffer
		gz := gzip.NewWriter(&compressed)
		tw := tar.NewWriter(gz)
		for range 1 + boolInt(fixture.duplicate) {
			if err := tw.WriteHeader(&tar.Header{Name: fixture.name, Typeflag: fixture.kind, Linkname: "/etc/passwd", Size: 0}); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if err := extractArchive(context.Background(), t.TempDir(), bytes.NewReader(compressed.Bytes())); err == nil {
			t.Fatal("unsafe archive accepted", fixture)
		}
	}
	if err := extractArchive(context.Background(), t.TempDir(), strings.NewReader("invalid gzip")); err == nil {
		t.Fatal("invalid compression accepted")
	}
}
func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestRecoveryIncludesAndRelocatesOperatorTrustMaterial(t *testing.T) {
	ctx := context.Background()
	env, _ := installation(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	server.Close()
	ca := filepath.Join(t.TempDir(), "operator-ca.pem")
	if err := os.WriteFile(ca, certificate, 0644); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("PIPED_PLUGIN_CA_FILE=\n"), []byte("PIPED_PLUGIN_CA_FILE="+ca+"\n"))
	if err := os.WriteFile(env, data, 0600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "recovery")
	password := []byte("independent recovery secret")
	if err := Export(ctx, env, archive, "v1.0.0-beta6", password); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "restored", ".env")
	if err := Restore(ctx, archive, target, password, store.Config{}); err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadConfiguration(target)
	if err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(filepath.Dir(target), "trusted-ca.pem")
	if settings.PluginCAFile != expected {
		t.Fatal("trust file retained original installation path")
	}
	restored, err := os.ReadFile(expected)
	if err != nil || !bytes.Equal(restored, certificate) {
		t.Fatal("operator trust material changed", err)
	}
}

func TestGeneratedArchiveLimitsApplyAcrossAllMembers(t *testing.T) {
	writer := &archiveWriter{Writer: tar.NewWriter(io.Discard)}
	if err := writer.WriteHeader(&tar.Header{Name: "database.jsonl.gz", Mode: 0600, Size: 1 << 40, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteHeader(&tar.Header{Name: "plugin-data/one", Mode: 0600, Size: 1, Typeflag: tar.TypeReg}); !errors.Is(err, ErrArchive) {
		t.Fatal("aggregate archive size was not bounded before writing", err)
	}
	writer = &archiveWriter{Writer: tar.NewWriter(io.Discard)}
	for i := range 70000 {
		if err := writer.WriteHeader(&tar.Header{Name: fmt.Sprint("plugin-data/", i), Mode: 0600, Size: 0, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.WriteHeader(&tar.Header{Name: "plugins/one", Mode: 0600, Size: 0, Typeflag: tar.TypeReg}); !errors.Is(err, ErrArchive) {
		t.Fatal("file count was reset at a directory boundary", err)
	}
}

func TestRecoveryRejectsMissingUnexpectedAndInvalidTrustMaterial(t *testing.T) {
	stage := t.TempDir()
	if err := validateArchivedCA(stage, true); err == nil {
		t.Fatal("required trust material missing")
	}
	if err := os.WriteFile(filepath.Join(stage, "trusted-ca.pem"), []byte("not a certificate"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateArchivedCA(stage, true); !errors.Is(err, ErrArchive) {
		t.Fatal("invalid trust material accepted", err)
	}
	if err := validateArchivedCA(stage, false); !errors.Is(err, ErrArchive) {
		t.Fatal("unexpected trust material enabled", err)
	}
}

func TestRestoreConfigurationCannotReplaceManagedInstallationFiles(t *testing.T) {
	for _, name := range []string{"piped.db", "piped.db-wal", "piped.db-shm", "configuration.env", "manifest.json", "database.jsonl.gz", "trusted-ca.pem", ".piped-restore-pending", ".piped-restored.json", ".piped-plugins-v1.0.0.json", ".piped-upgrade", ".piped-update-progress.json", ".piped-update.sock", "plugins", "plugin-data", "official"} {
		target := filepath.Join(t.TempDir(), "restored", name)
		if err := Restore(context.Background(), "not-opened", target, nil, store.Config{}); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatal("managed filename accepted as configuration", name)
		}
		if _, err := os.Stat(filepath.Dir(target)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("invalid restore published a directory", name, err)
		}
	}
	for _, name := range []string{".env", "private.env", "piped.env"} {
		if !validConfigurationName(name) {
			t.Fatal("supported custom configuration rejected", name)
		}
	}
	if !validMember("official/.piped-plugins-v1.0.0-beta6.json") {
		t.Fatal("official snapshot rejected")
	}
}

func TestExportNeverCapturesItsOwnSpoolOrPublishesInsideLiveState(t *testing.T) {
	env, _ := installation(t)
	root := filepath.Dir(env)
	alias := filepath.Join(t.TempDir(), "live-alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{root, filepath.Join(root, "plugins"), filepath.Join(root, "plugin-data"), alias} {
		target := filepath.Join(directory, "installation.piped-backup")
		if err := Export(context.Background(), env, target, "development", []byte("separate export passphrase")); err == nil {
			t.Fatal("export could capture its own staging files", directory)
		}
		if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unsafe export published data", err)
		}
	}
	if err := Export(context.Background(), env, filepath.Join(t.TempDir(), "missing", "backup"), "development", []byte("separate export passphrase")); err == nil {
		t.Fatal("missing export directory accepted")
	}
}
