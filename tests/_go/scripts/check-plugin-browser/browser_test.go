package browsercheck

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Pin both browser binaries and OS libraries; no npm packages are installed.
const browserImage = "mcr.microsoft.com/playwright:v1.64.1-noble@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f"

func TestNativePluginBrowserIsolation(t *testing.T) {
	if os.Getenv("PIPED_PLUGIN_BROWSER_CONTAINER_TESTS") != "1" {
		t.Skip("set PIPED_PLUGIN_BROWSER_CONTAINER_TESTS=1 to run the local Docker browser check")
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Fatal("the pinned browser fixture currently requires Linux amd64")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	run := func(t *testing.T, environment []string, program string, arguments ...string) []byte {
		t.Helper()
		command := exec.CommandContext(ctx, program, arguments...)
		command.Dir = root
		command.Env = append(os.Environ(), environment...)
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", program, strings.Join(arguments, " "), err, output)
		}
		return output
	}
	inspect := exec.CommandContext(ctx, "docker", "image", "inspect", browserImage)
	if err := inspect.Run(); err != nil {
		run(t, nil, "docker", "pull", browserImage)
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if output, err := exec.CommandContext(cleanup, "docker", "image", "rm", browserImage).CombinedOutput(); err != nil {
				t.Errorf("remove newly pulled browser image: %v\n%s", err, output)
			}
		})
	}
	run(t, []string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64"}, "go", "build", "-buildvcs=false", "-tags", "development", "-o", filepath.Join(work, "fixture"), "./tests/_go/scripts/check-plugin-browser/fixture/main.go")
	run(t, []string{"CGO_ENABLED=0", "GOOS=wasip1", "GOARCH=wasm"}, "go", "build", "-buildvcs=false", "-o", filepath.Join(work, "guest.wasm"), "./tests/_go/internal/plugins/testdata/guest/main.go")
	runner, err := os.ReadFile(filepath.Join(root, "tests/_go/scripts/check-plugin-browser/browser.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "browser.mjs"), runner, 0600); err != nil {
		t.Fatal(err)
	}
	vue, err := os.ReadFile(filepath.Join(root, "web/node_modules/vue/dist/vue.global.prod.js"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "vue.js"), vue, 0600); err != nil {
		t.Fatal(err)
	}
	results := map[string]json.RawMessage{}
	for _, engine := range []string{"chromium", "firefox", "webkit"} {
		t.Run(engine, func(t *testing.T) {
			container := "piped-plugin-browser-" + strings.ToLower(filepath.Base(filepath.Dir(work))) + "-" + engine
			t.Cleanup(func() {
				cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				// --rm covers normal exit; this also covers a cancelled or timed-out client.
				command := exec.CommandContext(cleanup, "docker", "rm", "-f", container)
				_ = command.Run()
			})
			output := run(t, nil, "docker", "run", "--rm", "--name", container,
				"--user", strconv.Itoa(os.Getuid())+":"+strconv.Itoa(os.Getgid()),
				"--network", "none", "--memory", "2g", "--cpus", "2", "--shm-size", "256m",
				"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only",
				"--tmpfs", "/tmp:rw,size=768m", "--mount", "type=bind,src="+work+",dst=/work,readonly",
				browserImage, "node", "/work/browser.mjs", engine)
			var report json.RawMessage
			for line := range bytes.SplitSeq(output, []byte{'\n'}) {
				if value, ok := bytes.CutPrefix(line, []byte("BROWSER_RESULT=")); ok {
					report = append(json.RawMessage(nil), value...)
				} else if len(line) > 0 {
					t.Log(string(line))
				}
			}
			var observations map[string]json.RawMessage
			if err := json.Unmarshal(report, &observations); err != nil || len(observations) == 0 {
				t.Fatalf("browser did not return a valid success report:\n%s", output)
			}
			for name, value := range observations {
				results[name] = value
			}
		})
	}
	if t.Failed() {
		return
	}
	if destination := os.Getenv("PIPED_PLUGIN_BROWSER_REPORT"); destination != "" {
		if !filepath.IsAbs(destination) {
			destination = filepath.Join(root, destination)
		}
		result, err := json.MarshalIndent(struct {
			Image   string                     `json:"image"`
			Results map[string]json.RawMessage `json:"results"`
		}{Image: browserImage, Results: results}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(destination, append(result, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		t.Logf("browser evidence: %s", destination)
	}
}
