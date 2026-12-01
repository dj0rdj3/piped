package plugins

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"testing"

	"piped/internal/store"
)

func wasmU32(value uint32) []byte { return binary.AppendUvarint(nil, uint64(value)) }

func wasmName(value string) []byte { return append(wasmU32(uint32(len(value))), value...) }

func wasmModule(sections ...[]byte) []byte {
	result := []byte{0, 97, 115, 109, 1, 0, 0, 0}
	for _, data := range sections {
		result = append(result, data...)
	}
	return result
}

// A small valid command recurses beyond the application budget, then prints a
// valid result. It cannot exhaust host memory even on the unfixed runtime.
func recursiveCommand(depth int64, repetitions int) []byte {
	imports := append([]byte{1}, wasmName("wasi_snapshot_preview1")...)
	imports = append(imports, wasmName("fd_write")...)
	imports = append(imports, 0, 2)
	exports := append([]byte{2}, wasmName("_start")...)
	exports = append(exports, 0, 1)
	exports = append(exports, wasmName("memory")...)
	exports = append(exports, 2, 0)
	argument := []byte{0x41}
	// Positive signed LEB128 for i32.const.
	for {
		part := byte(depth & 127)
		depth >>= 7
		if depth == 0 && part&64 == 0 {
			argument = append(argument, part)
			break
		}
		argument = append(argument, part|128)
	}
	start := []byte{0}
	for range repetitions {
		start = append(start, argument...)
		start = append(start, 0x10, 2)
	}
	start = append(start, 0x41, 1, 0x41, 0, 0x41, 1, 0x41, 16, 0x10, 0, 0x1a, 0x0b)
	recurse := []byte{0, 0x20, 0, 0x04, 0x40, 0x20, 0, 0x41, 1, 0x6b, 0x10, 2, 0x0b, 0x0b}
	code := append([]byte{2}, wasmU32(uint32(len(start)))...)
	code = append(code, start...)
	code = append(code, wasmU32(uint32(len(recurse)))...)
	code = append(code, recurse...)
	data := []byte{32, 0, 0, 0, 11, 0, 0, 0}
	data = append(data, make([]byte, 24)...)
	data = append(data, []byte(`{"data":{}}`+"\n")...)
	segment := append([]byte{1, 0, 0x41, 0, 0x0b}, wasmU32(uint32(len(data)))...)
	segment = append(segment, data...)
	return wasmModule(
		section(1, []byte{3, 0x60, 0, 0, 0x60, 1, 0x7f, 0, 0x60, 4, 0x7f, 0x7f, 0x7f, 0x7f, 1, 0x7f}),
		section(2, imports), section(3, []byte{2, 0, 1}), section(5, []byte{1, 1, 1, 1}),
		section(7, exports), section(10, code), section(11, segment),
	)
}

func TestGuestCallStackBudget(t *testing.T) {
	for _, test := range []struct {
		name        string
		depth       int64
		repetitions int
		allowed     bool
	}{
		{"ordinary", 16, 1, true},
		{"unwound-frames", 16, 600, true},
		{"exact-limit", 510, 1, true},
		{"over-limit", 511, 1, false},
		{"deep-recursion", 600, 1, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager := fixtureManager(t, manifest(), recursiveCommand(test.depth, test.repetitions), Config{})
			// Repeated invocations must receive independent frame budgets.
			for range 2 {
				_, err := manager.Invoke(context.Background(), store.Actor{}, "fixture", "echo", json.RawMessage(`{}`))
				if (err == nil) != test.allowed {
					t.Fatalf("allowed=%t: %v", test.allowed, err)
				}
			}
		})
	}
}

func TestPreflightRejectsOversizedFunctionBody(t *testing.T) {
	for _, size := range []int{65535, 65536, 65537} {
		body := append([]byte{0}, bytes.Repeat([]byte{1}, size-2)...)
		body = append(body, 0x0b)
		code := append([]byte{1}, wasmU32(uint32(len(body)))...)
		code = append(code, body...)
		if _, err := boundModule(wasmModule(section(10, code))); (err == nil) != (size <= 65536) {
			t.Fatalf("function body size %d: %v", size, err)
		}
	}
}

func TestGuestStartupUsesCallStackBudget(t *testing.T) {
	command := recursiveCommand(600, 1)
	reader := wasmReader{data: command[8:]}
	startup := bytes.Clone(command[:8])
	for len(reader.data) > 0 {
		id := reader.byte()
		body := reader.take(reader.number())
		if id == 10 {
			// Run _start as a module start function, before WASI's normal entry.
			startup = append(startup, section(8, []byte{1})...)
		}
		startup = append(startup, section(id, body)...)
	}
	manager := fixtureManager(t, manifest(), startup, Config{})
	if _, err := manager.Invoke(context.Background(), store.Actor{}, "fixture", "echo", json.RawMessage(`{}`)); err == nil {
		t.Fatal("module startup bypassed the call-stack budget")
	}
}

func TestHostCallRejectsInvalidResponseMemoryBeforeDispatch(t *testing.T) {
	manifest := manifest()
	manifest.Backend, manifest.Actions = "", []string{}
	manifest.Capabilities = []string{"hosts:write"}
	calls := 0
	manager := fixtureManager(t, manifest, nil, Config{Dispatch: func(context.Context, store.Actor, string, json.RawMessage) (any, error) {
		calls++
		return nil, nil
	}})
	exports := append([]byte{1}, wasmName("memory")...)
	exports = append(exports, 2, 0)
	module, err := manager.runtime.Instantiate(context.Background(), wasmModule(section(5, []byte{1, 1, 1, 1}), section(7, exports)))
	if err != nil {
		t.Fatal(err)
	}
	defer module.Close(context.Background())
	request := []byte(`{"method":"hosts.save","input":{}}`)
	if !module.Memory().Write(0, request) {
		t.Fatal("fixture memory unavailable")
	}
	ctx := context.WithValue(context.Background(), invocationKey{}, &invocation{entry: manager.entries[0]})
	for _, pointer := range []uint32{65535, 0xffffffff, 0xfffffff0} {
		if manager.hostCall(ctx, module, 0, uint32(len(request)), pointer, 64) != 0 {
			t.Fatal("invalid guest response buffer accepted")
		}
	}
	if calls != 0 {
		t.Fatalf("malformed host call performed %d mutations", calls)
	}
	if manager.hostCall(ctx, module, 0, uint32(len(request)), 65536-64, 64) == 0 || calls != 1 {
		t.Fatal("valid response buffer at the memory boundary rejected")
	}
}
