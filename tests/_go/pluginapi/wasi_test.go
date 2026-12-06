//go:build !wasip1 || !wasm

package pluginapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// This protocol fixture deliberately supplies faulty host responses as well as
// valid controls. Production sandbox/isolation tests use the actual Manager.
func TestWASISDKContracts(t *testing.T) {
	// Native builds ignore these WASI files. Read them explicitly so Go's test
	// cache tracks inputs consumed by the nested cross-compilation.
	for _, path := range []string{"call_wasm.go", "../tests/_go/pluginapi/sdk_wasm_test.go"} {
		if _, err := os.ReadFile(path); err != nil {
			t.Fatal("read WASI test dependency", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	directory := t.TempDir()
	binary := filepath.Join(directory, "sdk.wasm")
	arguments := []string{"test", "-c", "-o", binary}
	covered := testing.CoverMode() != ""
	if covered {
		arguments = append(arguments, "-cover", "-covermode=atomic", "-coverpkg=piped/pluginapi")
	}
	arguments = append(arguments, ".")
	build := exec.CommandContext(ctx, "go", arguments...)
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=wasip1", "GOARCH=wasm")
	vet := exec.CommandContext(ctx, "go", "vet", ".")
	vet.Env = build.Env
	if output, err := vet.CombinedOutput(); err != nil {
		t.Fatalf("vet WASI SDK tests: %v\n%s", err, output)
	}
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build WASI SDK tests: %v\n%s", err, output)
	}
	code, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	runtime := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter().WithMemoryLimitPages(1024).WithCloseOnContextDone(true))
	defer runtime.Close(context.Background())
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, runtime); err != nil {
		t.Fatal(err)
	}
	var fixtureErrors []error
	calls := map[string]int{}
	type file struct {
		data     []byte
		position int
		writable bool
	}
	files := map[uint32]*file{}
	nextHandle := uint32(0)
	committed := []byte("original fixture")
	host := runtime.NewHostModuleBuilder("piped_v1")
	host.NewFunctionBuilder().WithFunc(func(_ context.Context, module api.Module, requestPtr, requestLen, responsePtr, responseLen uint32) uint32 {
		if requestLen > 65536 || responseLen != 262144 {
			fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK exceeded the documented request/response memory bounds"))
			return 0
		}
		memory := module.Memory()
		data, ok := memory.Read(requestPtr, requestLen)
		if !ok {
			fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK supplied invalid request memory"))
			return 0
		}
		var request struct {
			Method string `json:"method"`
			Input  struct {
				Names         []string `json:"names"`
				Paths         []string `json:"paths"`
				Root          []string `json:"root"`
				Fields        []string `json:"fields"`
				TargetID      string   `json:"target_id"`
				TargetVersion int64    `json:"target_version"`
				Connection    string   `json:"connection"`
				Path          string   `json:"path"`
				Source        string   `json:"source"`
				Candidates    []struct {
					RemoteID string `json:"remote_id"`
					Name     string `json:"name"`
				} `json:"candidates"`
				CreateOnly bool   `json:"create_only"`
				Action     string `json:"action"`
				Version    int64  `json:"version"`
				Name       string `json:"name"`
				Handle     uint32 `json:"handle"`
			} `json:"input"`
		}
		if err := json.Unmarshal(data, &request); err != nil {
			fixtureErrors = append(fixtureErrors, err)
			return 0
		}
		calls[request.Method]++
		var response any = map[string]any{"data": map[string]string{"value": "fixture result"}}
		switch request.Method {
		case "fixture.reset":
			if len(files) != 0 {
				fixtureErrors = append(fixtureErrors, fmt.Errorf("previous SDK test leaked a file capability"))
			}
			committed = []byte("original fixture")
			response = map[string]any{"data": nil}
		case "fixture.success":
		case "fixture.zero":
			return 0
		case "fixture.oversized":
			return responseLen + 1
		case "fixture.malformed":
			memory.Write(responsePtr, []byte("not JSON"))
			return 8
		case "fixture.denied":
			response = map[string]any{"error": "Fixture capability denied"}
		case "fixture.wrong-type":
			response = map[string]any{"data": "not a number"}
		case "dns.lookup":
			if strings.Join(request.Input.Names, ",") != "app.test" {
				fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK changed DNS names"))
			}
			response = map[string]any{"data": []DNSResult{{Name: "app.test", Status: "resolved"}}}
		case "http.batch":
			if request.Input.Connection != "provider" || strings.Join(request.Input.Paths, ",") != "/inventory" || strings.Join(request.Input.Root, ",") != "data" || strings.Join(request.Input.Fields, ",") != "public" {
				fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK changed batch selection"))
			}
			response = map[string]any{"data": []HTTPResponse{{Source: "origin-fingerprint", Selected: SelectedObject{"public": json.RawMessage(`"inventory"`)}}}}
		case "http.request":
			if request.Input.Connection != "provider" || request.Input.Path != "/inventory" {
				fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK changed the reviewed connection or path"))
			}
			response = map[string]any{"data": HTTPResponse{Body: []byte("inventory"), Source: "origin-fingerprint"}}
		case "actions.status", "actions.configure":
			if request.Method == "actions.configure" && (request.Input.TargetID != "target" || request.Input.TargetVersion != 3 || request.Input.Version != 1) {
				fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK changed the selected target or optimistic versions"))
			}
			if request.Input.Action != "sync" {
				fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK changed tracked action"))
			}
			response = map[string]any{"data": ActionReport{Action: "sync", State: "failed", Notification: "sent", Version: 2}}
		case "notifications.list":
			response = map[string]any{"data": []NotificationChoice{{ID: "target", Name: "Ops", Enabled: true, Version: 3}}}
		case "schedule.get":
			response = map[string]any{"data": Schedule{Action: "sync", IntervalMinutes: 15, Enabled: true, Version: 2}}
		case "schedule.set":
			if request.Input.Action != "sync" || request.Input.Version != 2 {
				fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK changed the schedule optimistic version"))
			}
			response = map[string]any{"data": Schedule{Action: "sync", IntervalMinutes: 30, Enabled: false, Version: 3}}
		case "hosts.match":
			if request.Input.Source != "origin-fingerprint" || len(request.Input.Candidates) != 1 || request.Input.Candidates[0].RemoteID != "qemu/100" || request.Input.Candidates[0].Name != "app" {
				fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK changed host match candidates"))
			}
			response = map[string]any{"data": []bool{true}}
		case "hosts.reconcile":
			if request.Input.Source != "origin-fingerprint" || !request.Input.CreateOnly {
				fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK changed inventory origin identity"))
			}
			response = map[string]any{"data": SyncResult{Created: 2, Deleted: 3}}
		case "secrets.read":
			response = map[string]any{"data": []byte("fixture-private-token")}
		case "storage.list":
			response = map[string]any{"data": []FileInfo{{Name: "state", Size: int64(len(committed))}}}
		case "storage.delete":
			committed = nil
			response = map[string]any{"data": nil}
		case "storage.open-read", "storage.open-write":
			if request.Input.Name == "denied" {
				response = map[string]any{"error": "Fixture storage denied"}
				break
			}
			nextHandle++
			entry := &file{data: bytes.Clone(committed), writable: request.Method == "storage.open-write"}
			if entry.writable {
				entry.data = nil
			}
			files[nextHandle] = entry
			response = map[string]any{"data": map[string]any{"handle": nextHandle, "size": len(entry.data)}}
		case "storage.close-read", "storage.abort-write", "storage.commit-write":
			entry := files[request.Input.Handle]
			if entry == nil {
				fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK reused a retired handle"))
				return 0
			}
			if request.Method == "storage.commit-write" {
				if string(entry.data) != "replacement fixture" {
					fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK committed bytes other than the requested complete replacement"))
				}
				committed = bytes.Clone(entry.data)
			}
			delete(files, request.Input.Handle)
			response = map[string]any{"data": nil}
		default:
			fixtureErrors = append(fixtureErrors, fmt.Errorf("unexpected SDK method %q", request.Method))
			return 0
		}
		encoded, err := json.Marshal(response)
		if err != nil || uint32(len(encoded)) > responseLen || !memory.Write(responsePtr, encoded) {
			fixtureErrors = append(fixtureErrors, fmt.Errorf("fixture response could not be delivered"))
			return 0
		}
		return uint32(len(encoded))
	}).Export("call")
	host.NewFunctionBuilder().WithFunc(func(_ context.Context, module api.Module, operation, handle, pointer, length uint32) int32 {
		if length > 1048576 {
			fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK transfer exceeded one MiB"))
			return -1
		}
		if handle == 9001 {
			return -1
		}
		if handle == 9002 {
			return int32(length + 1)
		}
		if handle == 9003 {
			return int32(length) - 1
		}
		entry := files[handle]
		if entry == nil {
			fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK transferred using an unknown handle"))
			return -1
		}
		data, ok := module.Memory().Read(pointer, length)
		if !ok {
			fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK supplied invalid transfer memory"))
			return -1
		}
		if operation == 2 && entry.writable {
			entry.data = append(entry.data, data...)
			return int32(length)
		}
		if operation != 1 || entry.writable {
			fixtureErrors = append(fixtureErrors, fmt.Errorf("SDK used the wrong transfer direction"))
			return -1
		}
		count := copy(data, entry.data[entry.position:])
		entry.position += count
		return int32(count)
	}).Export("file_io")
	if _, err := host.Instantiate(ctx); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	config := wazero.NewModuleConfig().WithName("").WithArgs("sdk-tests", "-test.run=^TestWASI").WithStdout(&output).WithStderr(&output).WithSysNanotime().WithSysWalltime()
	if covered {
		config = config.WithFSConfig(wazero.NewFSConfig().WithDirMount(directory, "/coverage")).WithEnv("GOCOVERDIR", "/coverage").WithArgs("sdk-tests", "-test.run=^TestWASI", "-test.gocoverdir=/coverage")
	}
	module, err := runtime.InstantiateWithConfig(ctx, code, config)
	if module != nil {
		module.Close(context.Background())
	}
	if err != nil || !strings.Contains(output.String(), "PASS") || strings.Contains(output.String(), "FAIL") {
		t.Fatalf("WASI SDK contracts failed: %v\n%s", err, output.String())
	}
	if len(fixtureErrors) != 0 {
		t.Fatalf("WASI fixture assertions failed: %v", fixtureErrors)
	}
	for _, method := range []string{"fixture.success", "fixture.zero", "fixture.oversized", "fixture.malformed", "fixture.denied", "fixture.wrong-type"} {
		if calls[method] == 0 {
			t.Fatalf("SDK scenario was not reached: %s", method)
		}
	}
	if calls["fixture.never"] != 0 {
		t.Fatal("invalid SDK requests reached the host")
	}
	if len(files) != 0 {
		t.Fatal("SDK leaked live handles")
	}
	if covered {
		profile := os.Getenv("PIPED_WASI_COVERAGE_PROFILE")
		if profile == "" {
			profile = filepath.Join(directory, "sdk.out")
		}
		if err := os.MkdirAll(filepath.Dir(profile), 0700); err != nil {
			t.Fatal(err)
		}
		convert := exec.CommandContext(ctx, "go", "tool", "covdata", "textfmt", "-i="+directory, "-o="+profile)
		if output, err := convert.CombinedOutput(); err != nil {
			t.Fatalf("convert WASI coverage: %v\n%s", err, output)
		}
		data, err := os.ReadFile(profile)
		if err != nil || !bytes.Contains(data, []byte("piped/pluginapi/call_wasm.go:")) {
			t.Fatal("WASI-specific source is missing from its coverage profile", err)
		}
	}
}
