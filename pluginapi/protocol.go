// Package pluginapi provides the version 1 JSON protocol for WASI plugins.
// A plugin is a command that reads one Request from stdin and writes one Result
// to stdout. Compile with GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0.
package pluginapi

import "encoding/json"

type Request struct {
	API    int             `json:"api"`
	Action string          `json:"action"`
	Input  json.RawMessage `json:"input"`
}

type Result struct {
	Data  map[string]any `json:"data"`
	Error string         `json:"error,omitempty"`
}
