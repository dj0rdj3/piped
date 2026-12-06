package setup_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGosecProfilesPinningFailuresAndLocalOnlyAnalysis(t *testing.T) {
	for _, mode := range []string{"success", "install-failure", "failure-production", "failure-development", "failure-wasi", "custom-packages"} {
		t.Run(mode, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "project with spaces")
			tools := filepath.Join(root, "tools")
			for _, directory := range []string{tools, filepath.Join(root, "scripts")} {
				if err := os.MkdirAll(directory, 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"check-gosec.sh", "gosec.version"} {
				data, err := os.ReadFile(filepath.Join("../../../..", "scripts", name))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "scripts", name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			for source, target := range map[string]string{"testdata/gosec-go.sh": filepath.Join(tools, "go"), "testdata/gosec-scanner.sh": filepath.Join(root, "scanner")} {
				data, err := os.ReadFile(source)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, data, 0700); err != nil {
					t.Fatal(err)
				}
			}
			log := filepath.Join(root, "calls")
			directoryLog := filepath.Join(root, "temporary-directory")
			arguments := []string{filepath.Join(root, "scripts/check-gosec.sh")}
			if mode == "custom-packages" {
				arguments = append(arguments, "./internal/auth")
			}
			command := exec.Command("sh", arguments...)
			command.Env = append(os.Environ(), "PATH="+tools+":"+os.Getenv("PATH"), "CGO_ENABLED=1", "GOSEC_TEST_MODE="+mode,
				"GOSEC_TEST_LOG="+log, "GOSEC_TEST_DIRECTORY="+directoryLog, "GOSEC_TEST_SCANNER="+filepath.Join(root, "scanner"),
				"GOSEC_AI_API_KEY=fixture-must-not-leave-the-process", "GOSEC_AI_PROVIDER=fixture", "GOSEC_AI_BASE_URL=https://example.invalid")
			output, runErr := command.CombinedOutput()
			wantSuccess := mode == "success" || mode == "custom-packages"
			if (runErr == nil) != wantSuccess {
				t.Fatalf("unexpected scan result: %v\n%s", runErr, output)
			}
			location, err := os.ReadFile(directoryLog)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(strings.TrimSpace(string(location))); !os.IsNotExist(err) {
				t.Fatal("temporary scanner was retained", err)
			}
			if mode == "install-failure" {
				if _, err := os.Stat(log); !os.IsNotExist(err) {
					t.Fatal("scanner ran after installation failed", err)
				}
				return
			}
			calls, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
			if len(lines) != 3 {
				t.Fatalf("not every profile ran: %s", calls)
			}
			for index, profile := range []string{"production", "development", "wasi"} {
				if !strings.HasPrefix(lines[index], profile+"|") || strings.Contains(lines[index], "-no-fail") || strings.Contains(lines[index], "-exclude") {
					t.Fatalf("unsafe scan invocation: %s", lines[index])
				}
				if _, err := os.Stat(filepath.Join(root, "test-results", "gosec-"+profile+".json")); err != nil {
					t.Fatal("missing scan report", err)
				}
			}
			if !strings.Contains(lines[1], "-tags=development") || !strings.Contains(lines[2], "./pluginapi/...") {
				t.Fatal("missing development or WASI profile", string(calls))
			}
			if !strings.Contains(lines[2], "./bundled-plugins/...") {
				t.Fatal("WASI scan omits bundled plugin examples")
			}
			if mode == "custom-packages" {
				if !strings.Contains(lines[0], "./internal/auth") || strings.Contains(lines[0], "./cmd/...") {
					t.Fatal("custom scan inputs ignored")
				}
			} else if !strings.Contains(lines[0], "./bundled-plugins/... ./cmd/... ./internal/... ./pluginapi/... ./web ./scripts/...") {
				t.Fatal("default scan omits production or tooling sources")
			}
		})
	}
}
