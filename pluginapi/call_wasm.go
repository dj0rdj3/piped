//go:build wasip1 && wasm

package pluginapi

import (
	"encoding/json"
	"errors"
	"runtime"
	"unsafe"
)

//go:wasmimport piped_v1 call
func hostCall(requestPtr, requestLen, responsePtr, responseLen uint32) uint32

// Call invokes a capability declared in the package manifest. The host enforces
// both the package grant and the current caller's permissions on every call.
func Call(method string, input, result any) error {
	request, err := json.Marshal(struct {
		Method string `json:"method"`
		Input  any    `json:"input"`
	}{method, input})
	if err != nil {
		return err
	}
	if len(request) > 64*1024 {
		return errors.New("plugin request is too large")
	}
	response := make([]byte, 256*1024)
	size := hostCall(uint32(uintptr(unsafe.Pointer(&request[0]))), uint32(len(request)), uint32(uintptr(unsafe.Pointer(&response[0]))), uint32(len(response)))
	runtime.KeepAlive(request)
	runtime.KeepAlive(response)
	if size == 0 || size > uint32(len(response)) {
		return errors.New("plugin host call failed")
	}
	var envelope struct {
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	if err := json.Unmarshal(response[:size], &envelope); err != nil {
		return err
	}
	if envelope.Error != "" {
		return errors.New(envelope.Error)
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(envelope.Data, result)
}
