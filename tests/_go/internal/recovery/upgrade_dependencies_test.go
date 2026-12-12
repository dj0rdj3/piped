package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"piped/internal/config"
	"piped/internal/store"
)

const upgradeDependencyFault = "injected checkpoint dependency failure"

// Compile a failing storage dependency in a disposable overlay. Only the
// unchanged recovery coordinator is instrumented, so its declared failure
// contracts are exercised without adding runtime hooks to production code.
func TestUpgradeDeclaredDependencyFailuresRetainRecoveryState(t *testing.T) {
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repository := filepath.Clean(filepath.Join(working, "../.."))
	directory := t.TempDir()
	replacements := map[string]string{}
	entries, err := os.ReadDir(filepath.Join(repository, "tests/_go/internal/recovery"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "_test.go") {
			replacements[filepath.Join(repository, "internal/recovery", entry.Name())] = filepath.Join(repository, "tests/_go/internal/recovery", entry.Name())
		}
	}
	for _, dependency := range []struct{ file, before, after string }{
		{
			"schema.go",
			"func SchemaFingerprint() (string, error) { return schemaFingerprint(migrations) }",
			"func SchemaFingerprint() (string, error) {\nif os.Getenv(\"PIPED_TEST_UPGRADE_DEPENDENCY\") == \"fingerprint\" { return \"\", errors.New(\"" + upgradeDependencyFault + "\") }; return schemaFingerprint(migrations)\n}",
		},
		{
			"update_guard.go",
			"func WithUpdateAuthority(ctx context.Context, token string) (context.Context, error) {",
			"func WithUpdateAuthority(ctx context.Context, token string) (context.Context, error) {\nif os.Getenv(\"PIPED_TEST_UPGRADE_DEPENDENCY\") == \"authority\" { return nil, errors.New(\"" + upgradeDependencyFault + "\") }",
		},
		{
			"checkpoint_snapshot.go",
			"func ReleaseUpdateGuard(ctx context.Context, settings Config) error {",
			"func ReleaseUpdateGuard(ctx context.Context, settings Config) error {\nif os.Getenv(\"PIPED_TEST_UPGRADE_DEPENDENCY\") == \"release\" { return errors.New(\"" + upgradeDependencyFault + "\") }",
		},
		{
			"inspect.go",
			"func InspectDatabaseVersion(ctx context.Context, settings Config) (DatabaseVersion, error) {",
			"func InspectDatabaseVersion(ctx context.Context, settings Config) (DatabaseVersion, error) {\nif os.Getenv(\"PIPED_TEST_UPGRADE_DEPENDENCY\") == \"inspection\" { return DatabaseVersion{}, errors.New(\"" + upgradeDependencyFault + "\") }; if os.Getenv(\"PIPED_TEST_UPGRADE_DEPENDENCY\") == \"pending\" { schema, err := schemaFingerprint(migrations); return DatabaseVersion{Format: 2, Driver: \"sqlite\", Schema: schema, Pending: 1}, err }",
		},
		{
			"database.go",
			"func OpenDatabase(ctx context.Context, config Config) (*Store, error) {",
			"func OpenDatabase(ctx context.Context, config Config) (*Store, error) {\nif os.Getenv(\"PIPED_TEST_UPGRADE_DEPENDENCY\") == \"opening\" { return nil, errors.New(\"" + upgradeDependencyFault + "\") }",
		},
		{
			"checkpoint_restore.go",
			"func RestoreUpdateSnapshot(ctx context.Context, settings Config, input io.ReadSeeker) error {",
			"func RestoreUpdateSnapshot(ctx context.Context, settings Config, input io.ReadSeeker) error {\nif os.Getenv(\"PIPED_TEST_UPGRADE_DEPENDENCY\") == \"restoration\" { return errors.New(\"" + upgradeDependencyFault + "\") }",
		},
	} {
		path := filepath.Join(repository, "internal/store", dependency.file)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		source := string(data)
		if strings.Count(source, dependency.before) != 1 || strings.Count(source, "\"errors\"\n") != 1 {
			t.Fatal("dependency failure fixture no longer identifies one boundary", dependency.file)
		}
		if !strings.Contains(source, "\"os\"\n") {
			source = strings.Replace(source, "\"errors\"\n", "\"errors\"\n\t\"os\"\n", 1)
		}
		source = strings.Replace(source, dependency.before, dependency.after, 1)
		target := filepath.Join(directory, dependency.file)
		if err := os.WriteFile(target, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		replacements[path] = target
	}
	// The coordinator also propagates the standard path API's declared errors.
	// Substitute only that dependency in the disposable build; recovery source,
	// its counters and the installed toolchain remain unchanged.
	pathSource := filepath.Join(runtime.GOROOT(), "src/path/filepath/path.go")
	data, err := os.ReadFile(pathSource)
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	for _, boundary := range []struct{ signature, fault string }{
		{"func Abs(path string) (string, error) {", "absolute"},
		{"func Rel(basePath, targPath string) (string, error) {", "relative"},
	} {
		if strings.Count(source, boundary.signature) != 1 {
			t.Fatal("path dependency fixture no longer identifies one boundary", boundary.fault)
		}
		source = strings.Replace(source, boundary.signature, boundary.signature+"\nif os.Getenv(\"PIPED_TEST_UPGRADE_DEPENDENCY\") == \""+boundary.fault+"\" { return \"\", errors.New(\""+upgradeDependencyFault+"\") }", 1)
	}
	pathTarget := filepath.Join(directory, "path.go")
	if err := os.WriteFile(pathTarget, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	replacements[pathSource] = pathTarget
	entrySource := filepath.Join(runtime.GOROOT(), "src/os/file_unix.go")
	data, err = os.ReadFile(entrySource)
	if err != nil {
		t.Fatal(err)
	}
	const entryInfo = "func (d *unixDirent) Info() (FileInfo, error) {"
	if bytes.Count(data, []byte(entryInfo)) != 1 {
		t.Fatal("directory dependency fixture no longer identifies one metadata boundary")
	}
	entryBody := strings.Replace(string(data), entryInfo, entryInfo+"\nif Getenv(\"PIPED_TEST_UPGRADE_DEPENDENCY\") == \"directory-info\" && d.name == \"nested\" { return nil, ErrPermission }", 1)
	entryTarget := filepath.Join(directory, "file_unix.go")
	if err := os.WriteFile(entryTarget, []byte(entryBody), 0600); err != nil {
		t.Fatal(err)
	}
	replacements[entrySource] = entryTarget
	metadata, err := json.Marshal(struct{ Replace map[string]string }{replacements})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(directory, "overlay.json")
	if err := os.WriteFile(overlay, metadata, 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(directory, "recovery-faults")
	arguments := []string{"run", "./scripts/test-go", "test", "-c", "-overlay=" + overlay, "-o", binary}
	coverageDirectory := t.TempDir()
	if testing.CoverMode() != "" {
		arguments = append(arguments, "-coverpkg=piped/internal/recovery", "-covermode="+testing.CoverMode())
	}
	arguments = append(arguments, "./internal/recovery")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "go", arguments...)
	command.Dir = repository
	command.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("compile isolated dependency fixture: %v: %s", err, output)
	}
	for _, scenario := range []string{"absolute path", "relative path", "directory info", "fingerprint preparation", "fingerprint restore", "fingerprint startup", "authority preparation", "authority previous commit", "authority restore", "authority startup", "inspection preparation", "pending preparation", "opening preparation", "restoration restore", "release previous commit", "release cleanup", "release commit", "release startup"} {
		t.Run(scenario, func(t *testing.T) {
			arguments := []string{"-test.v", "-test.run=^TestUpgradeDependencyFailureHelper$"}
			if testing.CoverMode() != "" {
				arguments = append(arguments, "-test.gocoverdir="+coverageDirectory)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, binary, arguments...)
			command.Env = append(os.Environ(), "PIPED_TEST_UPGRADE_FAILURE_SCENARIO="+scenario)
			output, err := command.CombinedOutput()
			if err != nil || !strings.Contains(string(output), "--- PASS: TestUpgradeDependencyFailureHelper") {
				t.Fatalf("dependency failure lost recovery guarantees: %v: %s", err, output)
			}
		})
	}
	// Go test deliberately ignores counters from separately built metadata.
	// Export only the unchanged coordinator's counters as an explicit profile;
	// the normal coverage gate also requires this profile, as it does WASI data.
	if profile := os.Getenv("PIPED_RECOVERY_DEPENDENCY_COVERAGE_PROFILE"); profile != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		convert := exec.CommandContext(ctx, "go", "tool", "covdata", "textfmt", "-i="+coverageDirectory, "-o="+profile)
		if output, err := convert.CombinedOutput(); err != nil {
			t.Fatalf("collect unchanged recovery dependency coverage: %v: %s", err, output)
		}
	}
}

func TestUpgradeDependencyFailureHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_UPGRADE_FAILURE_SCENARIO")
	if scenario == "" {
		return
	}
	t.Setenv("PIPED_TEST_UPGRADE_DEPENDENCY", "")
	if scenario == "directory info" {
		source, target := t.TempDir(), t.TempDir()
		for _, directory := range []string{source, target} {
			if err := os.Mkdir(filepath.Join(directory, "nested"), 0755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(source, "nested", "state"), []byte("original state"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, "nested", "state"), []byte("candidate state"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PIPED_TEST_UPGRADE_DEPENDENCY", "directory-info")
		operationErr := restoreUpgradeDirectory(context.Background(), source, target, true)
		t.Setenv("PIPED_TEST_UPGRADE_DEPENDENCY", "")
		if !errors.Is(operationErr, os.ErrPermission) {
			t.Fatal("unreadable directory metadata was acknowledged during recovery", operationErr)
		}
		if actual, err := os.ReadFile(filepath.Join(target, "nested", "state")); err != nil || string(actual) != "candidate state" {
			t.Fatal("directory validation failure changed candidate files", err)
		}
		if err := restoreUpgradeDirectory(context.Background(), source, target, true); err != nil {
			t.Fatal("directory metadata failure prevented a complete retry", err)
		}
		for _, directory := range []string{source, target} {
			if actual, err := os.ReadFile(filepath.Join(directory, "nested", "state")); err != nil || string(actual) != "original state" {
				t.Fatal("failed directory inspection damaged source or restored data", err)
			}
		}
		return
	}
	if scenario == "absolute path" || scenario == "relative path" {
		directory := t.TempDir()
		before, err := os.Stat(directory)
		if err != nil {
			t.Fatal(err)
		}
		dependency, _, _ := strings.Cut(scenario, " ")
		t.Setenv("PIPED_TEST_UPGRADE_DEPENDENCY", dependency)
		path, operationErr := canonicalUpgradePath(directory)
		t.Setenv("PIPED_TEST_UPGRADE_DEPENDENCY", "")
		if operationErr == nil || !strings.Contains(operationErr.Error(), upgradeDependencyFault) || path != "" {
			t.Fatal("path dependency failure was acknowledged as a validated installation path", path, operationErr)
		}
		after, err := os.Stat(directory)
		if err != nil || !os.SameFile(before, after) {
			t.Fatal("failed path resolution changed installation storage", err)
		}
		if path, err := canonicalUpgradePath(directory); err != nil || path != directory {
			t.Fatal("path resolution could not be retried after dependency recovery", path, err)
		}
		return
	}
	// Keep the declared dependency failures independent of the SQL matrix: real
	// server transaction/session failures have their own database regressions.
	t.Setenv("PIPED_TEST_DATABASE_CONFIG", "")
	var envFile, schema, expectedPhase string
	ctx := context.Background()
	if strings.HasSuffix(scenario, "preparation") {
		envFile, _ = installationDatabase(t, "sqlite", "")
		var err error
		schema, err = store.SchemaFingerprint()
		if err != nil {
			t.Fatal(err)
		}
	} else {
		var state upgradeState
		var preparedSettings *config.Configuration
		var preparedDocument []byte
		var preparedRoot *os.Root
		envFile, preparedSettings, preparedDocument, preparedRoot, state, ctx = preparedUpgrade(t)
		schema, expectedPhase = state.TargetSchema, "ready"
		if scenario == "authority previous commit" || scenario == "release previous commit" {
			if err := CommitUpgrade(ctx, envFile, state.Target); err != nil {
				t.Fatal(err)
			}
			expectedPhase = "committed"
		} else if scenario == "release cleanup" {
			state.Phase, state.ArchiveSHA256, expectedPhase = "creating", "", "creating"
			if err := writeUpgradeState(preparedRoot, "current", preparedSettings, preparedDocument, state); err != nil {
				t.Fatal(err)
			}
		} else if scenario == "release startup" {
			state.Phase, expectedPhase = "committed", "committed"
			if err := writeUpgradeState(preparedRoot, "current", preparedSettings, preparedDocument, state); err != nil {
				t.Fatal(err)
			}
		} else if scenario == "release commit" {
			expectedPhase = "committed"
		} else if scenario == "restoration restore" {
			expectedPhase = "restoring"
		}
	}
	settings, err := config.LoadConfiguration(envFile)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenDatabase(ctx, upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal(err)
	}
	original, err := db.UserByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dependency, _, _ := strings.Cut(scenario, " ")
	t.Setenv("PIPED_TEST_UPGRADE_DEPENDENCY", dependency)
	switch {
	case strings.HasSuffix(scenario, "preparation"), strings.HasSuffix(scenario, "previous commit"):
		err = PrepareUpgrade(ctx, envFile, "v1.0.0-beta7", "v1.0.0", schema)
	case strings.HasSuffix(scenario, "restore"), scenario == "release cleanup":
		err = RollbackUpgrade(ctx, envFile)
	case scenario == "release commit":
		err = CommitUpgrade(ctx, envFile, "v1.0.0")
	case strings.HasSuffix(scenario, "startup"):
		var startup context.Context
		var gate *UpgradeGate
		startup, gate, err = UpgradeStartup(ctx, envFile, "v1.0.0")
		if startup != nil || gate != nil {
			t.Fatal("startup admitted migrations after a dependency failed")
		}
	default:
		t.Fatal("unknown upgrade dependency fixture")
	}
	expectedError := upgradeDependencyFault
	if dependency == "pending" {
		expectedError = "matching source application schema"
	}
	if err == nil || !strings.Contains(err.Error(), expectedError) {
		t.Fatal("declared dependency failure was not reached and propagated", err)
	}
	if (scenario == "release commit" || scenario == "release startup") && !errors.Is(err, ErrUpgradeCommitted) {
		t.Fatal("durable commit cleanup failure lost its irreversible decision", err)
	}
	status, err := InspectUpgrade(envFile)
	if err != nil || status.Phase != expectedPhase {
		t.Fatal("dependency failure changed the durable recovery decision", status.Phase, expectedPhase, err)
	}
	if dependency == "release" && scenario != "release previous commit" || dependency == "restoration" {
		ordinary, err := store.OpenDatabase(context.Background(), upgradeStoreConfig(settings))
		if ordinary != nil {
			ordinary.Close()
		}
		if !errors.Is(err, store.ErrUpdateInProgress) || ordinary != nil {
			t.Fatal("failed guard release allowed ordinary writes", err)
		}
	}
	t.Setenv("PIPED_TEST_UPGRADE_DEPENDENCY", "")
	if expectedPhase == "restoring" {
		if err := RollbackUpgrade(ctx, envFile); err != nil {
			t.Fatal("failed database restoration could not be retried", err)
		}
		if err := CommitUpgrade(ctx, envFile, "v1.0.0-beta7"); err != nil {
			t.Fatal("retried restoration could not resume its source release", err)
		}
	} else if expectedPhase == "creating" {
		if err := RollbackUpgrade(ctx, envFile); err != nil {
			t.Fatal("failed preparation could not be cleaned up", err)
		}
	} else if expectedPhase == "ready" || expectedPhase == "committed" {
		if err := CommitUpgrade(ctx, envFile, "v1.0.0"); err != nil {
			t.Fatal("retained checkpoint could not be committed after dependency recovery", err)
		}
	}
	db, err = store.OpenDatabase(context.Background(), upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	actual, err := db.UserByName(context.Background(), "admin")
	if err != nil || actual.ID != original.ID || actual.PasswordHash != original.PasswordHash {
		t.Fatal("dependency failure or retry damaged original credentials", err)
	}
}
