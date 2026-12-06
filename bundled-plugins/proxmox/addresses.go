package main

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"piped/pluginapi"
)

type inventoryResult struct {
	Source     string
	Hosts      []pluginapi.ImportedHost
	Present    []string
	Domains    map[string]string
	Warnings   map[string]string
	Unresolved map[string]bool
}

func (b backend) networkData(paths, fields []string, source string) ([]pluginapi.HTTPResponse, error) {
	result := []pluginapi.HTTPResponse{}
	for start := 0; start < len(paths); start += 128 {
		var batch []pluginapi.HTTPResponse
		end := min(start+128, len(paths))
		if err := b.call("http.batch", struct {
			Connection string   `json:"connection"`
			Paths      []string `json:"paths"`
			Root       []string `json:"root"`
			Fields     []string `json:"fields"`
		}{"proxmox", paths[start:end], []string{"data"}, fields}, &batch); err != nil || len(batch) != end-start {
			return nil, errInventory
		}
		for _, response := range batch {
			if response.Error == "" && response.Source != source {
				return nil, errInventory
			}
		}
		result = append(result, batch...)
	}
	return result, nil
}

func configText(config pluginapi.SelectedObject, key string) string {
	var value string
	_ = json.Unmarshal(config[key], &value)
	return value
}

func usableIP(value string) string {
	address, err := netip.ParseAddr(value)
	if err != nil {
		prefix, e := netip.ParsePrefix(value)
		if e != nil {
			return ""
		}
		address = prefix.Addr()
	}
	address = address.Unmap()
	if address.Zone() != "" || !address.IsGlobalUnicast() || address.IsLinkLocalUnicast() {
		return ""
	}
	return address.String()
}

func preferredIP(values []string) string {
	firstIPv6 := ""
	for _, value := range values {
		if ip := usableIP(value); ip != "" {
			if netip.MustParseAddr(ip).Is4() {
				return ip
			}
			if firstIPv6 == "" {
				firstIPv6 = ip
			}
		}
	}
	return firstIPv6
}

func configIP(config pluginapi.SelectedObject, kind string) string {
	values := []string{}
	for index := 0; index < 32; index++ {
		key := fmt.Sprintf("net%d", index)
		if kind == "qemu" {
			key = fmt.Sprintf("ipconfig%d", index)
		}
		for _, property := range strings.Split(configText(config, key), ",") {
			name, value, ok := strings.Cut(property, "=")
			if ok && (name == "ip" || name == "ip6") {
				values = append(values, value)
			}
		}
	}
	return preferredIP(values)
}

type agentInterface struct {
	Name      string `json:"name"`
	MAC       string `json:"hardware-address"`
	Addresses []struct {
		IP string `json:"ip-address"`
	} `json:"ip-addresses"`
}

func agentIP(data json.RawMessage, config pluginapi.SelectedObject) string {
	var interfaces []agentInterface
	if json.Unmarshal(data, &interfaces) != nil || len(interfaces) > 128 {
		return ""
	}
	for index := 0; index < 32; index++ {
		for _, property := range strings.Split(configText(config, fmt.Sprintf("net%d", index)), ",") {
			_, mac, ok := strings.Cut(property, "=")
			if !ok || strings.Count(mac, ":") != 5 {
				continue
			}
			for _, device := range interfaces {
				if strings.EqualFold(device.MAC, mac) {
					values := []string{}
					for _, address := range device.Addresses {
						values = append(values, address.IP)
					}
					if ip := preferredIP(values); ip != "" {
						return ip
					}
				}
			}
		}
	}
	values := []string{}
	for _, device := range interfaces {
		if device.Name == "lo" || slices.ContainsFunc([]string{"docker", "veth", "virbr", "br-"}, func(prefix string) bool { return strings.HasPrefix(device.Name, prefix) }) {
			continue
		}
		for _, address := range device.Addresses {
			values = append(values, address.IP)
		}
	}
	return preferredIP(values)
}

func (b backend) resolveAddresses(inventory *inventoryResult, guests map[string]guest) error {
	if len(inventory.Hosts) == 0 {
		return nil
	}
	names := []string{}
	for _, host := range inventory.Hosts {
		name := strings.ToLower(host.Host.Address)
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	var records []pluginapi.DNSResult
	if b.call("dns.lookup", struct {
		Names []string `json:"names"`
	}{names}, &records) != nil || len(records) != len(names) {
		return errInventory
	}
	statuses := map[string]string{}
	for index, record := range records {
		if record.Name != names[index] || !slices.Contains([]string{"resolved", "missing", "unavailable"}, record.Status) {
			return errInventory
		}
		statuses[record.Name] = record.Status
	}
	indices := []int{}
	paths := []string{}
	for index, host := range inventory.Hosts {
		name := host.Host.Address
		if statuses[strings.ToLower(name)] == "resolved" {
			continue
		}
		warning := "No DNS record matching " + name + "."
		if statuses[strings.ToLower(name)] == "unavailable" {
			warning = "Could not check the DNS record for " + name + "."
		}
		inventory.Warnings[host.RemoteID] = warning
		guest := guests[host.RemoteID]
		indices = append(indices, index)
		paths = append(paths, fmt.Sprintf("/api2/json/nodes/%s/%s/%d/config?current=1", guest.Node, guest.Type, guest.VMID))
	}
	fields := []string{"agent"}
	for index := 0; index < 32; index++ {
		fields = append(fields, fmt.Sprintf("net%d", index), fmt.Sprintf("ipconfig%d", index))
	}
	configs, err := b.networkData(paths, fields, inventory.Source)
	if err != nil {
		return err
	}
	agentIndices := []int{}
	agentPaths := []string{}
	for position, index := range indices {
		host := &inventory.Hosts[index]
		guest := guests[host.RemoteID]
		config := configs[position].Selected
		if ip := configIP(config, guest.Type); ip != "" {
			host.Host.Address = ip
		}
		agent := configText(config, "agent")
		enabled := slices.Contains(strings.Split(agent, ","), "1") || slices.Contains(strings.Split(agent, ","), "enabled=1")
		if guest.Type == "qemu" && guest.Status == "running" && (enabled || configs[position].Error != "") {
			agentIndices = append(agentIndices, position)
			agentPaths = append(agentPaths, fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/agent/network-get-interfaces", guest.Node, guest.VMID))
		}
	}
	agents, err := b.networkData(agentPaths, []string{"result"}, inventory.Source)
	if err != nil {
		return err
	}
	for position, configPosition := range agentIndices {
		if ip := agentIP(agents[position].Selected["result"], configs[configPosition].Selected); ip != "" {
			inventory.Hosts[indices[configPosition]].Host.Address = ip
		}
	}
	for _, index := range indices {
		host := inventory.Hosts[index]
		if _, err := netip.ParseAddr(host.Host.Address); err != nil {
			inventory.Unresolved[host.RemoteID] = true
		}
	}
	return nil
}

func (b backend) previewHosts(inventory inventoryResult) ([]map[string]string, error) {
	candidates := make([]pluginapi.HostCandidate, 0, len(inventory.Hosts))
	for _, host := range inventory.Hosts {
		candidates = append(candidates, pluginapi.HostCandidate{RemoteID: host.RemoteID, Name: host.Host.Name})
	}
	existing := map[string]bool{}
	if len(candidates) > 0 {
		var matches []bool
		if b.call("hosts.match", struct {
			Source     string                    `json:"source"`
			Candidates []pluginapi.HostCandidate `json:"candidates"`
		}{inventory.Source, candidates}, &matches) != nil || len(matches) != len(candidates) {
			return nil, errHostMatch
		}
		for index, match := range matches {
			existing[candidates[index].RemoteID] = match
		}
	}
	return hostPreview(inventory, existing), nil
}

func hostPreview(inventory inventoryResult, existing map[string]bool) []map[string]string {
	rows := []map[string]string{}
	for _, host := range inventory.Hosts {
		row := map[string]string{"name": host.Host.Name, "address": host.Host.Address, "tags": strings.Join(host.Host.Tags, ", "), "dns-warning": inventory.Warnings[host.RemoteID], "status": "Will import"}
		if existing == nil {
			row["status"] = "Status unavailable"
			row["status-warning"] = "The sync completed, but existing hosts could not be checked. Preview again to refresh."
		} else if existing[host.RemoteID] {
			row["status"] = "Already exists - skipped"
		} else if inventory.Unresolved[host.RemoteID] {
			row["status"] = "Skipped - no usable address"
		}
		if inventory.Unresolved[host.RemoteID] {
			row["address"] = "No usable address"
			row["address-warning"] = "The hostname cannot be resolved and no usable IP is available from the guest agent, LXC config or VM cloud-init. This host will be skipped during sync."
			row["dns-warning"] = ""
		}
		rows = append(rows, row)
	}
	return rows
}
