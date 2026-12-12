// Command test-go runs Go tooling with the separated package-private tests.
package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"piped/internal/config"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(arguments []string) error {
	sourceTree := len(arguments) > 0 && arguments[0] == "--source-tree"
	if sourceTree {
		arguments = arguments[1:]
	}
	var overlay string
	if len(arguments) > 0 && strings.HasPrefix(arguments[0], "--overlay=") {
		overlay = strings.TrimPrefix(arguments[0], "--overlay=")
		arguments = arguments[1:]
		if sourceTree || overlay == "" {
			return fmt.Errorf("--overlay requires a path and cannot be combined with --source-tree")
		}
	}
	if len(arguments) == 0 {
		return fmt.Errorf("usage: go run ./scripts/test-go [--source-tree | --overlay=PATH] <go command> [arguments]")
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	replacements, err := testOverlay(root)
	if err != nil {
		return err
	}
	directory, err := os.MkdirTemp("", "piped-test-overlay-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	if overlay != "" {
		if err := mergeOverlayFile(overlay, replacements); err != nil {
			return err
		}
	}
	command := exec.Command("go", arguments...) // #nosec G204 G702 -- Explicit operator Go arguments are passed as argv to a fixed executable, without a shell.
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	command.Env = os.Environ()
	if testingCommand(arguments) {
		command.Env = isolatedTestEnvironment(command.Env)
	}
	if sourceTree {
		// Source analyzers that open files themselves cannot read Go build overlays.
		if err := scanSourceTree(root, directory, replacements); err != nil {
			return err
		}
		command.Dir = directory
	} else {
		data, err := json.Marshal(struct{ Replace map[string]string }{replacements})
		if err != nil {
			return err
		}
		overlay := filepath.Join(directory, "overlay.json")
		if err := os.WriteFile(overlay, data, 0600); err != nil {
			return err
		}
		goFlags := strings.TrimSpace(os.Getenv("GOFLAGS") + " " + strconv.Quote("-overlay="+overlay))
		command.Env = append(command.Env, "GOFLAGS="+goFlags)
	}
	return command.Run()
}

// Put an explicit test overlay into the inherited GOFLAGS overlay too. Otherwise
// nested builds (including WASI guests) silently compile the original sources.
func mergeOverlayFile(overlay string, replacements map[string]string) error {
	data, err := os.ReadFile(overlay) // #nosec G304 G703 -- This developer CLI accepts an explicit operator-owned overlay path, with the same file access as go test -overlay; no application or network input reaches it.
	if err != nil {
		return err
	}
	var supplied struct{ Replace map[string]string }
	if err := json.Unmarshal(data, &supplied); err != nil {
		return err
	}
	for target, source := range supplied.Replace {
		replacements[target] = source
	}
	return nil
}

func scanSourceTree(root, destination string, replacements map[string]string) error {
	// Copy public build inputs only; never include deployment data, keys or caches.
	for _, name := range []string{"go.mod", "go.sum", "bundled-plugins", "cmd", "internal", "pluginapi", "scripts", "tests", "web/embed.go", "web/dist"} {
		err := filepath.WalkDir(filepath.Join(root, name), func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			base := entry.Name()
			if entry.IsDir() {
				switch base {
				case ".git", ".cache", ".tools", "data", "bin", "node_modules":
					return filepath.SkipDir
				}
			} else if base == ".env" || strings.HasPrefix(base, ".env.") ||
				strings.HasSuffix(base, ".db") || strings.HasSuffix(base, ".db-shm") ||
				strings.HasSuffix(base, ".db-wal") || strings.HasSuffix(base, ".log") {
				return nil
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			target := filepath.Join(destination, relative)
			if entry.IsDir() {
				return os.MkdirAll(target, 0700)
			}
			if !entry.Type().IsRegular() {
				return fmt.Errorf("scan input must be a regular file: %s", path)
			}
			return copySource(path, target)
		})
		if err != nil {
			return err
		}
	}
	for target, source := range replacements {
		relative, err := filepath.Rel(root, target)
		if err != nil {
			return err
		}
		if err := copySource(source, filepath.Join(destination, relative)); err != nil {
			return err
		}
	}
	return nil
}

func copySource(source, target string) error {
	data, err := os.ReadFile(source) // #nosec G304 -- Source paths come from checked regular build inputs and the trusted test overlay.
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	return os.WriteFile(target, data, 0600) // #nosec G703 -- Targets are derived from root-relative build paths inside the newly created scan directory.
}

func testOverlay(root string) (map[string]string, error) {
	tests := filepath.Join(root, "tests", "_go")
	replacements := make(map[string]string)
	err := filepath.WalkDir(tests, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		relative, err := filepath.Rel(tests, path)
		if err != nil {
			return err
		}
		target := filepath.Join(root, relative)
		// Packages containing only tests run directly from tests/_go.
		sources, err := filepath.Glob(filepath.Join(filepath.Dir(target), "*.go"))
		if err != nil {
			return err
		}
		if len(sources) == 0 {
			return nil
		}
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			return fmt.Errorf("test overlay target must not exist: %s", target)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("test source must be a regular file: %s", path)
		}
		replacements[target] = path
		return nil
	})
	return replacements, err
}

// Preserve test controls and build caches while removing deployment selectors.
// Tests may set their own temporary settings after the test process starts.
func isolatedTestEnvironment(environment []string) []string {
	result := make([]string, 0, len(environment))
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		if name == "PIPED_ENV_FILE" || config.IsRuntimeSetting(name) {
			continue
		}
		result = append(result, entry)
	}
	return result
}

func testingCommand(arguments []string) bool {
	index := 0
	if len(arguments) > 0 && arguments[0] == "-C" {
		index = 2
	} else if len(arguments) > 0 && strings.HasPrefix(arguments[0], "-C=") {
		index = 1
	}
	return index < len(arguments) && (arguments[index] == "test" || arguments[index] == "vet")
}
