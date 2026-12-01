// This is a protocol/security fixture, not a bundled product plugin.
package main

import (
	"encoding/json"
	"fmt"
	"io"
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
	case "secret":
		var input struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(request.Input, &input)
		value, err := pluginapi.ReadSecret(input.Name)
		data["denied"] = err != nil
		data["matches"] = string(value) == "fixture-private-token"
		clear(value)
	case "files":
		var input struct {
			Operation string `json:"operation"`
			Name      string `json:"name"`
			Data      []byte `json:"data"`
			Size      int64  `json:"size"`
		}
		_ = json.Unmarshal(request.Input, &input)
		var err error
		switch input.Operation {
		case "write":
			err = pluginapi.WriteFile(input.Name, input.Data)
		case "read":
			data["value"], err = pluginapi.ReadFile(input.Name)
		case "list":
			data["files"], err = pluginapi.ListFiles()
		case "delete":
			err = pluginapi.DeleteFile(input.Name)
		case "stream-write":
			var writer *pluginapi.FileWriter
			writer, err = pluginapi.CreateFile(input.Name)
			if err == nil {
				defer writer.Close()
				chunk := make([]byte, 1024*1024)
				chunk[0] = 0xa5
				chunk[len(chunk)-1] = 0x5a
				for remaining := input.Size; remaining > 0 && err == nil; {
					var count int
					count, err = writer.Write(chunk[:min(int64(len(chunk)), remaining)])
					remaining -= int64(count)
				}
				if err == nil {
					err = writer.Commit()
				}
			}
		case "stream-read":
			var reader *pluginapi.FileReader
			reader, err = pluginapi.OpenFile(input.Name)
			if err == nil {
				defer reader.Close()
				data["bytes"], err = io.Copy(io.Discard, reader)
			}
		case "abort-write":
			var writer *pluginapi.FileWriter
			writer, err = pluginapi.CreateFile(input.Name)
			if err == nil {
				_, err = writer.Write([]byte("unfinished"))
			}
			// Invocation cleanup must abort even when package code omits Close.

		}
		data["denied"] = err != nil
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
