// This is a protocol/security fixture, not a bundled product plugin.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"piped/pluginapi"
)

func main() {
	var request pluginapi.Request
	if json.NewDecoder(os.Stdin).Decode(&request) != nil {
		os.Exit(2)
	}
	data := map[string]any{}
	switch request.Action {
	case "echo":
		data["input"] = json.RawMessage(request.Input)
	case "inspect":
		_, err := os.ReadFile(".env")
		data["filesystem_denied"] = err != nil
		data["environment_empty"] = len(os.Environ()) == 0
	case "hosts":
		var hosts any
		err := pluginapi.Call("hosts.list", map[string]any{}, &hosts)
		data["denied"] = err != nil
		if err == nil {
			data["hosts"] = hosts
		}
	case "write":
		var host any
		err := pluginapi.Call("hosts.save", json.RawMessage(request.Input), &host)
		data["denied"] = err != nil
		if err == nil {
			data["host"] = host
		}
	case "unknown":
		data["denied"] = pluginapi.Call("credentials.list", nil, nil) != nil
	case "loop":
		for {
		}
	case "flood":
		fmt.Print(strings.Repeat("x", 300*1024))
		return
	case "malformed":
		fmt.Print("not JSON")
		return
	case "error":
		panic("private runtime diagnostics")
	case "memory":
		data["length"] = len(make([]byte, 128*1024*1024))
	}
	_ = json.NewEncoder(os.Stdout).Encode(pluginapi.Result{Data: data})
}
