package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestExplicitOverlayReachesNativeTestsAndNestedBuilds(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	writeFixture(t, root, "go.mod", "module overlayfixture\n\ngo 1.27.5\n")
	source := writeFixture(t, root, "internal/example/source.go", "package example\nconst Value = \"original\"\n")
	writeFixture(t, root, "internal/example/nested/main.go", `package main

import (
	"fmt"
	"overlayfixture/internal/example"
)

func main() {
	fmt.Print(example.Value)
}
`)
	unit := writeFixture(t, root, "tests/_go/internal/example/source_test.go", `package example

import (
	"os"
	"os/exec"
	"testing"
)

func TestOverlay(t *testing.T) {
	want := os.Getenv("PIPED_EXPECTED_OVERLAY_VALUE")
	if Value != want {
		t.Fatalf("native source: %q, want %q", Value, want)
	}
	output, err := exec.Command("go", "run", "./nested").CombinedOutput()
	if err != nil || string(output) != want {
		t.Fatalf("nested source: %q %v, want %q", output, err, want)
	}
	if err := os.WriteFile(os.Getenv("PIPED_OVERLAY_RECEIPT"), []byte(want), 0600); err != nil {
		t.Fatal(err)
	}
}
`)
	receipt := filepath.Join(root, "scenario-receipt")
	t.Setenv("PIPED_OVERLAY_RECEIPT", receipt)
	checkReceipt := func(want string) {
		t.Helper()
		data, err := os.ReadFile(receipt)
		if err != nil || string(data) != want {
			t.Fatalf("native/nested scenario was not completed: %q %v", data, err)
		}
		if err := os.Remove(receipt); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PIPED_EXPECTED_OVERLAY_VALUE", "original")
	if err := run([]string{"test", "-count=1", "./internal/example"}); err != nil {
		t.Fatal("unmodified native/nested control failed", err)
	}
	checkReceipt("original")
	changed := writeFixture(t, root, "mutations/source.go", "package example\nconst Value = \"changed by overlay\"\n")
	data, err := json.Marshal(map[string]any{"Replace": map[string]string{source: changed, filepath.Join(root, "internal/example/source_test.go"): unit}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := writeFixture(t, root, "mutation overlay.json", string(data))
	t.Setenv("PIPED_EXPECTED_OVERLAY_VALUE", "changed by overlay")
	if err := run([]string{"--overlay=" + overlay, "test", "-count=1", "./internal/example"}); err != nil {
		t.Fatal("explicit overlay did not reach both test processes", err)
	}
	checkReceipt("changed by overlay")
}

func TestOverlayFilePreservesPrivateTestsAndExplicitOverrides(t *testing.T) {
	root := t.TempDir()
	overlay := writeFixture(t, root, "overlay.json", `{"Replace":{"source":"mutated","private-test":"explicit-test"}}`)
	replacements := map[string]string{"private-test": "default-test", "other-test": "retained"}
	if err := mergeOverlayFile(overlay, replacements); err != nil || !reflect.DeepEqual(replacements, map[string]string{"source": "mutated", "private-test": "explicit-test", "other-test": "retained"}) {
		t.Fatal("overlay lost private tests or explicit replacements", replacements, err)
	}
}

func TestOverlayFileRejectsUnreadableMalformedOrAmbiguousOptions(t *testing.T) {
	root := t.TempDir()
	malformed := writeFixture(t, root, "invalid.json", "not JSON")
	for _, path := range []string{filepath.Join(root, "missing.json"), malformed} {
		replacements := map[string]string{"private-test": "preserved"}
		if err := mergeOverlayFile(path, replacements); err == nil || !reflect.DeepEqual(replacements, map[string]string{"private-test": "preserved"}) {
			t.Fatal("invalid overlay proceeded or altered private test mappings", replacements, err)
		}
	}
	t.Chdir(root)
	writeFixture(t, root, "internal/example/source.go", "package example\n")
	writeFixture(t, root, "tests/_go/internal/example/source_test.go", "package example\n")
	for _, arguments := range [][]string{
		{"--overlay=" + malformed, "test"},
		{"--overlay=", "test"},
		{"--overlay=" + malformed},
		{"--source-tree", "--overlay=" + malformed, "test"},
	} {
		if err := run(arguments); err == nil {
			t.Fatal("invalid wrapper overlay executed Go", arguments)
		}
	}
}

func TestRepositoryKeepsTestsOutOfImplementation(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bundled-plugins", "cmd", "internal", "pluginapi", "scripts", "web/src"} {
		err := filepath.WalkDir(filepath.Join(root, name), func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if strings.HasSuffix(entry.Name(), "_test.go") || strings.HasSuffix(entry.Name(), ".test.js") {
				t.Errorf("test must move to a mirrored test directory: %s", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func writeFixture(t *testing.T, root, name, contents string) string {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOverlayPreservesPrivateTestsAndSkipsStandalonePackages(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "internal/example/source.go", "package example\n")
	unit := writeFixture(t, root, "tests/_go/internal/example/source_test.go", "package example\n")
	writeFixture(t, root, "tests/_go/internal/example/testdata/guest/main.go", "package main\n")
	writeFixture(t, root, "tests/_go/integration/server_test.go", "package integration\n")
	replacements, err := testOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(replacements) != 1 || replacements[filepath.Join(root, "internal/example/source_test.go")] != unit {
		t.Fatalf("unexpected overlay: %#v", replacements)
	}
	if _, err := os.Stat(filepath.Join(root, "internal/example/source_test.go")); !os.IsNotExist(err) {
		t.Fatalf("overlay wrote a test into the source tree: %v", err)
	}
}

func TestOverlayRejectsConflictingTestsAndSymlinks(t *testing.T) {
	for _, conflict := range []string{"existing target", "source symlink"} {
		t.Run(conflict, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, "internal/example/source.go", "package example\n")
			unit := writeFixture(t, root, "tests/_go/internal/example/source_test.go", "package example\n")
			if conflict == "existing target" {
				writeFixture(t, root, "internal/example/source_test.go", "package example\n")
			} else {
				if err := os.Remove(unit); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(root, "internal/example/source.go"), unit); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := testOverlay(root); err == nil {
				t.Fatal("accepted an ambiguous or indirect test source")
			}
		})
	}
}

func TestRunForwardsArgumentsAndCleansOverlayOnSuccessAndFailure(t *testing.T) {
	for _, status := range []string{"0", "23"} {
		t.Run(status, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			writeFixture(t, root, "internal/example/source.go", "package example\n")
			writeFixture(t, root, "tests/_go/internal/example/source_test.go", "package example\n")
			report := filepath.Join(root, "arguments")
			goTool := writeFixture(t, root, "bin/go", `#!/bin/sh
if [ "${PIPED_DATABASE_DSN+x}" = x ] || [ "${PIPED_ENV_FILE+x}" = x ]; then exit 87; fi
printf '%s\n' "$GOFLAGS" "$@" > "$PIPED_WRAPPER_REPORT"
exit "$PIPED_WRAPPER_STATUS"
`)
			if err := os.Chmod(goTool, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", filepath.Dir(goTool))
			t.Setenv("PIPED_WRAPPER_REPORT", report)
			t.Setenv("PIPED_WRAPPER_STATUS", status)
			t.Setenv("GOFLAGS", "-mod=readonly")
			t.Setenv("PIPED_DATABASE_DSN", "must-not-reach-the-go-test-process")
			t.Setenv("PIPED_ENV_FILE", "/must-not-read/production.env")
			temporary := filepath.Join(root, "temporary overlays")
			if err := os.Mkdir(temporary, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TMPDIR", temporary)
			err := run([]string{"test", "-run", "-overlay=Test With Spaces", "./internal/example"})
			if (err != nil) != (status != "0") {
				t.Fatalf("exit status %s: %v", status, err)
			}
			data, err := os.ReadFile(report)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) != 5 || !strings.HasPrefix(lines[0], `-mod=readonly "-overlay=`) ||
				lines[1] != "test" || lines[2] != "-run" || lines[3] != "-overlay=Test With Spaces" || lines[4] != "./internal/example" {
				t.Fatalf("arguments or inherited flags changed: %q", data)
			}
			entries, err := os.ReadDir(temporary)
			if err != nil || len(entries) != 0 {
				t.Fatalf("overlay was not cleaned: %v %v", entries, err)
			}
		})
	}
}

func TestScanTreeProvidesPrivateTestsWithoutDeploymentData(t *testing.T) {
	root, destination := t.TempDir(), t.TempDir()
	for _, name := range []string{
		"go.mod", "go.sum", "bundled-plugins/example/main.go", "cmd/piped/main.go", "internal/example/source.go",
		"pluginapi/api.go", "scripts/setup.sh", "web/embed.go", "web/dist/index.html",
		"tests/_go/internal/example/source_test.go",
	} {
		writeFixture(t, root, name, name)
	}
	privateInputs := []string{
		".env", "data/piped.db", ".cache/marker", ".git/config", "cmd/.env",
		"internal/private.db", "tests/.cache/marker", "scripts/debug.log",
	}
	for _, name := range privateInputs {
		writeFixture(t, root, name, "private")
	}
	replacements, err := testOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := scanSourceTree(root, destination, replacements); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"internal/example/source.go", "web/dist/index.html", "internal/example/source_test.go"} {
		data, err := os.ReadFile(filepath.Join(destination, name))
		if err != nil || len(data) == 0 {
			t.Fatalf("missing scan input %s: %v", name, err)
		}
	}
	for _, name := range privateInputs {
		if _, err := os.Lstat(filepath.Join(destination, name)); !os.IsNotExist(err) {
			t.Errorf("private input copied: %s (%v)", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "internal/example/source_test.go")); !os.IsNotExist(err) {
		t.Fatalf("scan changed the original source tree: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "cmd/leak.go")); err != nil {
		t.Fatal(err)
	}
	if err := scanSourceTree(root, t.TempDir(), replacements); err == nil {
		t.Fatal("scan followed a symlink to private data")
	}
}

func TestRuntimeEnvironmentCannotRedirectIsolatedTestProcesses(t *testing.T) {
	environment := []string{"PATH=/tools", "PIPED_ENV_FILE=/private/production.env", "PIPED_DATABASE_DSN=must-not-reach-a-test", "PIPED_DATABASE_DRIVER=postgres", "PIPED_DATABASE_PATH=/private/production.db", "PIPED_DATA_DIRECTORY=/private/production", "PIPED_ENCRYPTION_KEY=private-key", "PIPED_LISTEN=127.0.0.1:8099", "PIPED_PUBLIC_URL=https://production.example", "PIPED_TRUSTED_PROXIES=0.0.0.0/0", "PIPED_LOG_RETENTION_DAYS=1", "PIPED_SSH_HOST_KEY_APPROVAL=false", "PIPED_PLUGIN_DIRECTORY=/private/plugins", "PIPED_PLUGIN_DATA_DIRECTORY=/private/plugin-data", "PIPED_PLUGIN_CA_FILE=/private/ca.pem", "PIPED_PLUGIN_APPROVALS=private-approvals", "PIPED_TEST_DATABASE_CONFIG=/fixture/database.json", "PIPED_WASI_COVERAGE_PROFILE=/fixture/sdk.out", "PIPED_RECOVERY_CONTAINER_TESTS=1", "PIPED_RECOVERY_TEST_BINARY=/fixture/piped"}
	expected := []string{"PATH=/tools", "PIPED_TEST_DATABASE_CONFIG=/fixture/database.json", "PIPED_WASI_COVERAGE_PROFILE=/fixture/sdk.out", "PIPED_RECOVERY_CONTAINER_TESTS=1", "PIPED_RECOVERY_TEST_BINARY=/fixture/piped"}
	if actual := isolatedTestEnvironment(environment); !reflect.DeepEqual(actual, expected) {
		t.Fatal("deployment settings escaped into test processes or fixture controls were removed")
	}
}

func TestRuntimeIsolationRecognizesGoTestAndVetWithGlobalDirectoryFlags(t *testing.T) {
	for _, fixture := range []struct {
		arguments []string
		isolated  bool
	}{
		{nil, false}, {[]string{"test", "./..."}, true}, {[]string{"vet", "./..."}, true},
		{[]string{"-C", "/fixture", "test", "./..."}, true}, {[]string{"-C=/fixture", "vet", "./..."}, true},
		{[]string{"-C"}, false}, {[]string{"-C=/fixture"}, false}, {[]string{"run", "./cmd/piped"}, false},
	} {
		if testingCommand(fixture.arguments) != fixture.isolated {
			t.Fatal("Go command environment boundary changed", fixture.arguments)
		}
	}
}
