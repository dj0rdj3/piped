package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckpointReaderRejectsUnsupportedTrustedMigrationShapes(t *testing.T) {
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repository := filepath.Clean(filepath.Join(working, "../.."))
	directory := t.TempDir()
	path := filepath.Join(repository, "internal/store/migrations/sqlite/001_users.sql")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(data, []byte("CREATE TABLE users (")) != 1 {
		t.Fatal("migration-shape fixture did not select exactly one table definition")
	}
	// A future, valid SQL migration may use a shape the checkpoint's restricted
	// catalog cannot represent. Substitute only this embedded resource in a
	// disposable build; immutable migration files and Go source stay unchanged.
	changed := bytes.Replace(data, []byte("CREATE TABLE users ("), []byte("CREATE TABLE \"users\" ("), 1)
	migration := filepath.Join(directory, "users.sql")
	if err := os.WriteFile(migration, changed, 0600); err != nil {
		t.Fatal(err)
	}
	replacements := map[string]string{path: migration}
	entries, err := os.ReadDir(filepath.Join(repository, "tests/_go/internal/store"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "_test.go") {
			replacements[filepath.Join(repository, "internal/store", entry.Name())] = filepath.Join(repository, "tests/_go/internal/store", entry.Name())
		}
	}
	metadata, err := json.Marshal(struct{ Replace map[string]string }{replacements})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(directory, "overlay.json")
	if err := os.WriteFile(overlay, metadata, 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(directory, "catalog-shape")
	coverageDirectory := t.TempDir()
	arguments := []string{"run", "./scripts/test-go", "test", "-c", "-overlay=" + overlay, "-o", binary}
	if testing.CoverMode() != "" {
		arguments = append(arguments, "-coverpkg=piped/internal/store", "-covermode="+testing.CoverMode())
	}
	arguments = append(arguments, "./internal/store")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "go", arguments...)
	command.Dir = repository
	command.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("compile isolated migration dependency: %v: %s", err, output)
	}
	arguments = []string{"-test.v", "-test.run=^TestCheckpointMigrationShapeHelper$"}
	if testing.CoverMode() != "" {
		arguments = append(arguments, "-test.gocoverdir="+coverageDirectory)
	}
	command = exec.CommandContext(ctx, binary, arguments...)
	command.Env = append(os.Environ(), "PIPED_TEST_CHECKPOINT_MIGRATION_SHAPE=1")
	if output, err := command.CombinedOutput(); err != nil || !strings.Contains(string(output), "--- PASS: TestCheckpointMigrationShapeHelper") {
		t.Fatalf("reader accepted an unsupported trusted catalog: %v: %s", err, output)
	}
	if profile := os.Getenv("PIPED_STORE_CATALOG_COVERAGE_PROFILE"); profile != "" {
		convert := exec.CommandContext(ctx, "go", "tool", "covdata", "textfmt", "-i="+coverageDirectory, "-o="+profile)
		if output, err := convert.CombinedOutput(); err != nil {
			t.Fatalf("collect unchanged store catalog coverage: %v: %s", err, output)
		}
	}
}

func TestCheckpointMigrationShapeHelper(t *testing.T) {
	if os.Getenv("PIPED_TEST_CHECKPOINT_MIGRATION_SHAPE") != "1" {
		return
	}
	ctx := context.Background()
	db, err := OpenDatabase(ctx, Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "data", "source.db")})
	if err != nil {
		t.Fatal("quoted migration must be accepted by the real SQL engine", err)
	}
	defer db.Close()
	if _, err := db.InitAdmin(ctx, "shape-admin", "original credentials"); err != nil {
		t.Fatal(err)
	}
	version, err := db.DatabaseVersion(ctx)
	if err != nil || ValidateSnapshotVersion(version) != nil || version.Pending != 0 {
		t.Fatal("trusted migration fixture did not produce valid current version metadata", version, err)
	}
	var output bytes.Buffer
	compressed := gzip.NewWriter(&output)
	if err := json.NewEncoder(compressed).Encode(checkpointSnapshotHeader{Format: 1, Database: version}); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateUpdateSnapshot(ctx, bytes.NewReader(output.Bytes())); err == nil || !strings.Contains(err.Error(), "unsupported update checkpoint table definition") {
		t.Fatal("reader ignored a trusted catalog it could not reconstruct", err)
	}
	account, err := db.UserByName(ctx, "shape-admin")
	if err != nil || account.PasswordHash != "original credentials" {
		t.Fatal("rejected catalog changed source credentials", err)
	}
	if active, err := db.UpdateGuardActive(ctx); err != nil || active {
		t.Fatal("catalog validation claimed database ownership", active, err)
	}
}
