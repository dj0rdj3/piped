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

//go:wasmimport piped_v1 file_io
func hostFileIO(operation, handle, pointer, length uint32) int32

func fileIO(operation, handle uint32, data []byte) int32 {
	if len(data) == 0 {
		return 0
	}
	count := hostFileIO(operation, handle, uint32(uintptr(unsafe.Pointer(&data[0]))), uint32(len(data))) // #nosec G103 G115 -- The wasm32 ABI requires 32-bit memory pointers; slice lengths fit wasm32 int and KeepAlive pins data.
	runtime.KeepAlive(data)
	return count
}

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
	defer clear(response)
	size := hostCall(uint32(uintptr(unsafe.Pointer(&request[0]))), uint32(len(request)), uint32(uintptr(unsafe.Pointer(&response[0]))), uint32(len(response))) // #nosec G103 G115 -- The wasm32 ABI uses 32-bit pointers; buffers are capped at 64/256 KiB and both stay live.
	runtime.KeepAlive(request)
	runtime.KeepAlive(response)
	if size == 0 || size > uint32(len(response)) { // #nosec G115 -- The response buffer has the fixed 256 KiB bound.
		return errors.New("plugin host call failed")
	}
	var envelope struct {
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	defer func() { clear(envelope.Data) }()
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
