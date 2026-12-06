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
	case "network", "preview-network":
		records, err := pluginapi.LookupHosts([]string{"app.test"})
		if err != nil {
			_ = json.NewEncoder(os.Stdout).Encode(pluginapi.Result{Data: data, Error: "DNS unavailable"})
			return
		}
		responses, err := pluginapi.GetMany("provider", []string{"/inventory"}, []string{"data"}, []string{"public"})
		if err != nil {
			_ = json.NewEncoder(os.Stdout).Encode(pluginapi.Result{Data: data, Error: "HTTP unavailable"})
			return
		}
		data["dns"], data["responses"] = records, responses
	case "preview-options":
		for _, method := range []string{"storage.write", "storage.open-write", "hosts.save", "hosts.delete", "hosts.reconcile", "schedule.set", "actions.configure", "secrets.read"} {
			input := map[string]any{}
			if method == "storage.write" {
				input["name"], input["data"] = "preview.bin", []byte("must not save")
			}
			if method == "secrets.read" {
				input["name"] = "token"
			}
			if err := pluginapi.Call(method, input, nil); err == nil {
				_ = json.NewEncoder(os.Stdout).Encode(pluginapi.Result{Data: data, Error: "preview gained a write capability"})
				return
			}
		}
		data["settings"] = json.RawMessage(request.Input)
	case "connection-test":
		var response pluginapi.HTTPResponse
		err := pluginapi.Call("http.request", map[string]string{"connection": "provider", "path": "/inventory"}, &response)
		if err != nil || string(request.Input) != "{}" {
			_ = json.NewEncoder(os.Stdout).Encode(pluginapi.Result{Data: data, Error: "private connection diagnostics"})
			return
		}
		for _, method := range []string{"secrets.read", "storage.list", "storage.write", "storage.open-write", "hosts.list", "hosts.match", "hosts.save", "hosts.delete", "hosts.reconcile", "credentials.list", "schedule.get", "schedule.set", "actions.status", "actions.configure", "notifications.list"} {
			input := map[string]any{}
			if method == "secrets.read" || method == "storage.open-write" {
				input["name"] = "token"
			}
			if method == "storage.write" {
				input["name"], input["data"] = "token", []byte("must not persist")
			}
			if pluginapi.Call(method, input, nil) == nil {
				_ = json.NewEncoder(os.Stdout).Encode(pluginapi.Result{Data: data, Error: "connection test gained another host capability"})
				return
			}
		}
		data["provider_body"] = string(response.Body)
	case "native-options":
		data["settings"] = map[string]any{"value": "Saved draft", "credential": "fixture-key"}
		data["credentials"] = []map[string]string{{"value": "fixture-key", "label": "Fixture SSH key"}}
	case "echo", "connection-check":
		data["input"] = json.RawMessage(request.Input)
	case "inspect":
		_, err := os.ReadFile(".env")
		data["filesystem_denied"] = err != nil
		data["environment_empty"] = len(os.Environ()) == 0
	case "matches", "preview-matches":
		var matches []bool
		err := pluginapi.Call("hosts.match", json.RawMessage(request.Input), &matches)
		data["denied"] = err != nil
		if err == nil {
			data["matches"] = matches
		}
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
	case "rejected":
		_ = json.NewEncoder(os.Stdout).Encode(pluginapi.Result{Data: data, Error: "Fixture rejection"})
		return
	case "error":
		panic("private runtime diagnostics")
	case "memory":
		data["length"] = len(make([]byte, 128*1024*1024))
	}
	_ = json.NewEncoder(os.Stdout).Encode(pluginapi.Result{Data: data})
}
