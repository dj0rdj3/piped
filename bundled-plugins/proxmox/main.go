// Proxmox is an ordinary WASI plugin. It depends only on the public plugin SDK
// and the Go standard library; it receives no ambient filesystem or networking.
package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"piped/pluginapi"
)

var dnsName = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)
var errOptions = errors.New("use a valid SSH username, domain, credential, and interval between 1 and 1440 minutes")
var errHostMatch = errors.New("existing hosts could not be checked; refresh the preview before syncing")
var errInventory = errors.New("invalid or oversized Proxmox inventory; no hosts were changed")

type settings struct {
	Notification string `json:"notification"`
	Username     string `json:"username"`
	Domain       string `json:"domain"`
	Credential   string `json:"credential"`
	Tags         string `json:"tags"`
	Pools        string `json:"pools"`
	Automatic    bool   `json:"automatic"`
	Interval     int    `json:"interval"`
}

type guest struct {
	ID       string `json:"id"`
	VMID     int    `json:"vmid"`
	Type     string `json:"type"`
	Name     string `json:"name"`
	Node     string `json:"node"`
	Tags     string `json:"tags"`
	Pool     string `json:"pool"`
	Template int    `json:"template"`
	Status   string `json:"status"`
}

type credential struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type backend struct{ call func(string, any, any) error }

func main() { run(os.Stdin, os.Stdout, backend{call: pluginapi.Call}) }

func run(input io.Reader, output io.Writer, b backend) {
	result := pluginapi.Result{Data: map[string]any{}}
	var request pluginapi.Request
	decoder := json.NewDecoder(io.LimitReader(input, 64*1024+1))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF || request.API != 1 {
		result.Error = "invalid plugin request"
	} else {
		data, err := b.execute(request)
		if err != nil {
			result.Error = err.Error()
		} else {
			result.Data = data
		}
	}
	_ = json.NewEncoder(output).Encode(result)
}

func (b backend) readSettings() (settings, error) {
	value := settings{Username: "root", Interval: 15}
	var files []pluginapi.FileInfo
	if err := b.call("storage.list", struct{}{}, &files); err != nil {
		return value, errors.New("plugin storage is unavailable")
	}
	if !slices.ContainsFunc(files, func(file pluginapi.FileInfo) bool { return file.Name == "settings.json" }) {
		return value, nil
	}
	var data []byte
	if err := b.call("storage.read", struct {
		Name string `json:"name"`
	}{"settings.json"}, &data); err != nil || json.Unmarshal(data, &value) != nil {
		return value, errors.New("saved plugin options could not be read")
	}
	return value, nil
}

func validate(value settings) error {
	if value.Username == "" || len(value.Username) > 128 || !utf8.ValidString(value.Username) ||
		strings.ContainsFunc(value.Username, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return errOptions
	}
	if value.Domain != "" && (!dnsName.MatchString(value.Domain) || len(value.Domain) > 253) {
		return errOptions
	}
	if value.Interval < 1 || value.Interval > 1440 || len(value.Tags) > 2000 || len(value.Pools) > 2000 {
		return errOptions
	}
	if id, err := hex.DecodeString(value.Credential); err != nil || len(id) != 16 {
		return errOptions
	}
	return nil
}

func (b backend) get(path string, target any) (string, error) {
	var response pluginapi.HTTPResponse
	if err := b.call("http.request", struct {
		Connection string `json:"connection"`
		Path       string `json:"path"`
	}{"proxmox", "/api2/json" + path}, &response); err != nil {
		return "", errors.New("Proxmox request failed; check the configured address, token, and read permissions")
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(response.Body, &envelope) != nil || len(envelope.Data) == 0 || string(envelope.Data) == "null" || json.Unmarshal(envelope.Data, target) != nil {
		return "", errInventory
	}
	return response.Source, nil
}

func filter(value string) []string {
	result := []string{}
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			result = append(result, part)
		}
	}
	return result
}

func (b backend) inventory(value settings) (inventoryResult, error) {
	var guests []guest
	source, err := b.get("/cluster/resources?type=vm", &guests)
	if err != nil {
		return inventoryResult{}, err
	}
	if len(guests) > 1000 {
		return inventoryResult{}, errInventory
	}
	hosts := []pluginapi.ImportedHost{}
	present := []string{}
	domains := map[string]string{}
	names := map[string]bool{}
	byID := map[string]guest{}
	includedTags, includedPools := filter(value.Tags), filter(value.Pools)
	for _, guest := range guests {
		_, duplicate := byID[guest.ID]
		if (guest.Type != "qemu" && guest.Type != "lxc") || guest.VMID < 100 || guest.VMID > 999999999 || guest.ID != fmt.Sprintf("%s/%d", guest.Type, guest.VMID) || duplicate || !dnsName.MatchString(guest.Node) || strings.Contains(guest.Node, ".") {
			return inventoryResult{}, errInventory
		}
		byID[guest.ID] = guest
		present = append(present, guest.ID)
		tags := []string{}
		for _, tag := range strings.Split(guest.Tags, ";") {
			if tag = strings.TrimSpace(tag); tag != "" {
				tags = append(tags, tag)
			}
		}
		if guest.Template != 0 {
			continue
		}
		if len(includedPools) > 0 && !slices.Contains(includedPools, guest.Pool) {
			continue
		}
		if len(includedTags) > 0 && !slices.ContainsFunc(tags, func(tag string) bool { return slices.Contains(includedTags, tag) }) {
			continue
		}
		domain := value.Domain
		if domain == "" {
			var found bool
			domain, found = domains[guest.Node]
			if !found {
				var dns struct {
					Search string `json:"search"`
				}
				dnsSource, err := b.get("/nodes/"+guest.Node+"/dns", &dns)
				if err != nil {
					return inventoryResult{}, err
				}
				if dnsSource != source {
					return inventoryResult{}, errInventory
				}
				if fields := strings.Fields(dns.Search); len(fields) > 0 {
					domain = strings.TrimSuffix(fields[0], ".")
				}
				if domain != "" && (!dnsName.MatchString(domain) || len(domain) > 253) {
					return inventoryResult{}, errInventory
				}
				domains[guest.Node] = domain
			}
		}
		address := guest.Name
		if domain != "" && !strings.Contains(address, ".") {
			address += "." + domain
		}
		if !dnsName.MatchString(address) || len(address) > 253 || guest.Name == "" || len(guest.Name) > 100 || names[strings.ToLower(guest.Name)] {
			return inventoryResult{}, errInventory
		}
		names[strings.ToLower(guest.Name)] = true
		hosts = append(hosts, pluginapi.ImportedHost{RemoteID: guest.ID, Host: pluginapi.Host{Name: guest.Name, Address: address, Port: 22, Username: value.Username, CredentialID: value.Credential, Tags: tags}})
	}
	result := inventoryResult{Source: source, Hosts: hosts, Present: present, Domains: domains, Warnings: map[string]string{}, Unresolved: map[string]bool{}}
	if err := b.resolveAddresses(&result, byID); err != nil {
		return inventoryResult{}, err
	}
	return result, nil
}

func (b backend) execute(request pluginapi.Request) (map[string]any, error) {
	data := map[string]any{}
	if request.Action == "test-connection" {
		var guests []guest
		if _, err := b.get("/cluster/resources?type=vm", &guests); err != nil {
			return data, err
		}
		if len(guests) > 1000 {
			return data, errInventory
		}
		nodes := map[string]bool{}
		for _, guest := range guests {
			if !dnsName.MatchString(guest.Node) || strings.Contains(guest.Node, ".") {
				return data, errInventory
			}
			if nodes[guest.Node] {
				continue
			}
			var dns struct {
				Search string `json:"search"`
			}
			if _, err := b.get("/nodes/"+guest.Node+"/dns", &dns); err != nil {
				return data, err
			}
			nodes[guest.Node] = true
		}
		return data, nil
	}
	value, err := b.readSettings()
	if err != nil {
		return data, err
	}
	var current pluginapi.Schedule
	if err := b.call("schedule.get", struct{}{}, &current); err != nil {
		return data, errors.New("sync options could not be loaded")
	}
	value.Automatic, value.Interval = current.Enabled, 15
	if current.Version > 0 {
		value.Interval = current.IntervalMinutes
	}
	switch request.Action {
	case "status", "preview", "configure":
		var report pluginapi.ActionReport
		if err := b.call("actions.status", pluginapi.ReportOptions{Action: "sync"}, &report); err != nil {
			return data, errors.New("last-sync status could not be loaded")
		}
		var targets []pluginapi.NotificationChoice
		if err := b.call("notifications.list", struct{}{}, &targets); err != nil {
			return data, errors.New("notification targets could not be loaded")
		}
		notifications := []map[string]string{{"value": "none", "label": "Disabled"}}
		for _, target := range targets {
			if target.Enabled {
				notifications = append(notifications, map[string]string{"value": target.ID, "label": target.Name})
			}
		}
		value.Notification = report.TargetID
		if value.Notification == "" {
			value.Notification = "none"
		}
		data["notifications"] = notifications
		var credentials []credential
		if err := b.call("credentials.list", struct{}{}, &credentials); err != nil {
			return data, errors.New("SSH credentials could not be loaded")
		}
		choices := []map[string]string{}
		for _, credential := range credentials {
			choices = append(choices, map[string]string{"value": credential.ID, "label": credential.Name})
		}
		data["credentials"] = choices
		if request.Action != "status" {
			decoder := json.NewDecoder(bytes.NewReader(request.Input))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&value) != nil || validate(value) != nil || !slices.ContainsFunc(credentials, func(credential credential) bool {
				return credential.ID == value.Credential
			}) {
				return data, errOptions
			}
			targetID := value.Notification
			if targetID == "none" || targetID == "" {
				targetID = ""
			}
			targetVersion := int64(0)
			if targetID != "" {
				index := slices.IndexFunc(targets, func(target pluginapi.NotificationChoice) bool { return target.ID == targetID && target.Enabled })
				if index < 0 {
					return data, errors.New("select an enabled notification target or disable failure notifications")
				}
				targetVersion = targets[index].Version
			}
			inventory, err := b.inventory(value)
			if err != nil {
				return data, err
			}
			if value.Domain == "" && len(inventory.Domains) == 1 {
				for _, domain := range inventory.Domains {
					value.Domain = domain
				}
			}
			rows, err := b.previewHosts(inventory)
			if err != nil {
				return data, err
			}
			data["hosts"] = rows
			if request.Action == "preview" {
				data["settings"] = value
				return data, nil
			}
			if err := b.call("actions.configure", pluginapi.ReportOptions{Action: "sync", TargetID: targetID, TargetVersion: targetVersion, Version: report.Version}, nil); err != nil {
				return data, errors.New("failure notification options could not be saved")
			}
			encoded, _ := json.Marshal(map[string]string{"username": value.Username, "domain": value.Domain, "credential": value.Credential, "tags": value.Tags, "pools": value.Pools})
			if err := b.call("storage.write", struct {
				Name string `json:"name"`
				Data []byte `json:"data"`
			}{"settings.json", encoded}, nil); err != nil {
				return data, errors.New("plugin options could not be saved")
			}
			if err := b.call("schedule.set", pluginapi.Schedule{Action: "sync", IntervalMinutes: value.Interval, Enabled: value.Automatic, Version: current.Version}, nil); err != nil {
				return data, errors.New("options saved, but the sync schedule could not be updated")
			}
		}
		data["settings"] = value
	case "sync":
		if validate(value) != nil {
			return data, errOptions
		}
		inventory, err := b.inventory(value)
		if err != nil {
			return data, err
		}
		imports := []pluginapi.ImportedHost{}
		for _, host := range inventory.Hosts {
			if !inventory.Unresolved[host.RemoteID] {
				imports = append(imports, host)
			}
		}
		if err := b.call("hosts.reconcile", struct {
			Source     string                   `json:"source"`
			Hosts      []pluginapi.ImportedHost `json:"hosts"`
			Present    []string                 `json:"present"`
			CreateOnly bool                     `json:"create_only"`
		}{inventory.Source, imports, inventory.Present, true}, nil); err != nil {
			return data, errors.New("sync could not be confirmed; check credential references, then refresh hosts before retrying")
		}
		rows, err := b.previewHosts(inventory)
		if err != nil {
			// Host writes have committed; a failed preview refresh must not change
			// their recorded sync outcome or claim that their status is known.
			rows = hostPreview(inventory, nil)
		}
		data["hosts"] = rows
	default:
		return data, errors.New("unknown plugin action")
	}
	return data, nil
}
