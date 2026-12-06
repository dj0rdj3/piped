package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"piped/pluginapi"
	"reflect"
	"strings"
	"testing"
)

func TestIPCandidatesRejectNonHostAddresses(t *testing.T) {
	for _, value := range []string{"", "dhcp", "auto", "bad", "127.0.0.1", "::1", "0.0.0.0", "::", "169.254.1.1", "fe80::1", "ff02::1", "224.0.0.1", "fe80::1%eth0", "192.0.2.1/99"} {
		if usableIP(value) != "" {
			t.Fatal("non-host address accepted", value)
		}
	}
	for value, want := range map[string]string{"192.0.2.1/24": "192.0.2.1", "2001:db8::7/64": "2001:db8::7", "::ffff:192.0.2.1": "192.0.2.1"} {
		if usableIP(value) != want {
			t.Fatal(value)
		}
	}
	if preferredIP([]string{"2001:db8::1", "192.0.2.3"}) != "192.0.2.3" || preferredIP([]string{"::1", "2001:db8::2"}) != "2001:db8::2" {
		t.Fatal("IP family preference changed")
	}
	if configIP(pluginapi.SelectedObject{"net0": json.RawMessage(`"ip=dhcp,ip6=2001:db8::4/64,gw=192.0.2.1"`)}, "lxc") != "2001:db8::4" {
		t.Fatal("LXC IPv6 lost")
	}
}

func TestAgentPrefersConfiguredInterfacesAndSkipsVirtualNetworks(t *testing.T) {
	data := json.RawMessage(`[{"name":"docker0","hardware-address":"00:00:00:00:00:01","ip-addresses":[{"ip-address":"172.17.0.1"}]},{"name":"eth0","hardware-address":"AA:BB:CC:DD:EE:FF","ip-addresses":[{"ip-address":"2001:db8::1"},{"ip-address":"192.0.2.11"}]}]`)
	config := pluginapi.SelectedObject{"net0": json.RawMessage(`"virtio=aa:bb:cc:dd:ee:ff,bridge=vmbr0"`)}
	if agentIP(data, config) != "192.0.2.11" || agentIP(data, nil) != "192.0.2.11" {
		t.Fatal("agent chose a container bridge")
	}
	if agentIP(json.RawMessage(`bad`), nil) != "" {
		t.Fatal("invalid agent result accepted")
	}
	if agentIP(json.RawMessage(`[{"name":"lo","ip-addresses":[{"ip-address":"192.0.2.1"}]}]`), nil) != "" {
		t.Fatal("loopback interface chosen")
	}
	large := make([]agentInterface, 129)
	encoded, _ := json.Marshal(large)
	if agentIP(encoded, nil) != "" {
		t.Fatal("oversized interface list accepted")
	}
}

func TestDNSFailuresChooseGuestIPsAndKeepWarnings(t *testing.T) {
	f := newFixture(t)
	f.inventory = `{"data":[{"id":"qemu/100","vmid":100,"type":"qemu","name":"vm","node":"pve1","status":"running"},{"id":"lxc/101","vmid":101,"type":"lxc","name":"ct","node":"pve1"},{"id":"qemu/102","vmid":102,"type":"qemu","name":"cloud","node":"pve1","status":"stopped"},{"id":"lxc/103","vmid":103,"type":"lxc","name":"unknown","node":"pve1"}]}`
	call := func(method string, input, target any) error {
		if method == "dns.lookup" {
			return json.Unmarshal([]byte(`[{"name":"vm.lab.test","status":"missing"},{"name":"ct.lab.test","status":"missing"},{"name":"cloud.lab.test","status":"missing"},{"name":"unknown.lab.test","status":"unavailable"}]`), target)
		}
		if method != "http.batch" {
			return f.call(method, input, target)
		}
		encoded, _ := json.Marshal(input)
		var request struct {
			Paths  []string `json:"paths"`
			Fields []string `json:"fields"`
		}
		if err := json.Unmarshal(encoded, &request); err != nil {
			t.Fatal(err)
		}
		responses := []pluginapi.HTTPResponse{}
		for _, path := range request.Paths {
			fields := pluginapi.SelectedObject{}
			switch path {
			case "/api2/json/nodes/pve1/qemu/100/config?current=1":
				fields["agent"] = json.RawMessage(`"1"`)
				fields["ipconfig0"] = json.RawMessage(`"ip=192.0.2.1/24"`)
			case "/api2/json/nodes/pve1/lxc/101/config?current=1":
				fields["net0"] = json.RawMessage(`"name=eth0,ip=192.0.2.2/24"`)
			case "/api2/json/nodes/pve1/qemu/102/config?current=1":
				fields["ipconfig0"] = json.RawMessage(`"ip=192.0.2.3/24"`)
			case "/api2/json/nodes/pve1/lxc/103/config?current=1":
				fields["net0"] = json.RawMessage(`"ip=dhcp"`)
			case "/api2/json/nodes/pve1/qemu/100/agent/network-get-interfaces":
				fields["result"] = json.RawMessage(`[{"name":"eth0","ip-addresses":[{"ip-address":"192.0.2.9"}]}]`)
			default:
				t.Fatal("unexpected discovery endpoint", path)
			}
			responses = append(responses, pluginapi.HTTPResponse{Source: strings.Repeat("a", 64), Selected: fields})
		}
		encoded, _ = json.Marshal(responses)
		return json.Unmarshal(encoded, target)
	}
	inventory, err := (backend{call: call}).inventory(options())
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, host := range inventory.Hosts {
		got = append(got, host.Host.Address)
	}
	if !reflect.DeepEqual(got, []string{"192.0.2.9", "192.0.2.2", "192.0.2.3", "unknown.lab.test"}) {
		t.Fatal(got)
	}
	if !inventory.Unresolved["lxc/103"] || len(inventory.Unresolved) != 1 {
		t.Fatal("unresolved guest was not marked for skipping", inventory.Unresolved)
	}
	if inventory.Warnings["qemu/100"] != "No DNS record matching vm.lab.test." || inventory.Warnings["lxc/103"] != "Could not check the DNS record for unknown.lab.test." {
		t.Fatal(inventory.Warnings)
	}
	data, err := (backend{call: call}).execute(request("preview", options()))
	if err != nil || !strings.Contains(string(mustJSON(data["hosts"])), "dns-warning") {
		t.Fatal("preview lost DNS warnings", data, err)
	}
	f.saved = mustJSON(options())
	f.files = []pluginapi.FileInfo{{Name: "settings.json"}}
	synced, err := (backend{call: call}).execute(request("sync", nil))
	if err != nil || !strings.Contains(string(mustJSON(synced["hosts"])), "No DNS record matching vm.lab.test.") {
		t.Fatal("manual sync lost warnings", synced, err)
	}
	if len(f.imported) != 3 || len(f.present) != 4 {
		t.Fatal("unresolved guest imported or omitted from existence snapshot", f.imported, f.present)
	}
	for _, host := range f.imported {
		if host.RemoteID == "lxc/103" {
			t.Fatal("unresolved host reached reconciliation")
		}
	}
	preview := synced["hosts"].([]map[string]string)
	if preview[3]["status"] != "Skipped - no usable address" || preview[3]["dns-warning"] != "" || !strings.Contains(preview[3]["address-warning"], "This host will be skipped during sync.") || preview[3]["address"] != "No usable address" {
		t.Fatal("unresolved preview warning missing", preview[3])
	}
	if synced["message"] != nil {
		t.Fatal("sync added a redundant confirmation message", synced)
	}
}

func TestAddressDiscoveryRejectsBrokenBrokerResults(t *testing.T) {
	for _, failure := range []string{"dns-call", "dns-count", "dns-name", "dns-status", "http-call", "http-count", "http-source", "http-unavailable"} {
		t.Run(failure, func(t *testing.T) {
			f := newFixture(t)
			call := func(method string, input, target any) error {
				if method == "dns.lookup" {
					if failure == "dns-call" {
						return errors.New("unavailable")
					}
					records := []pluginapi.DNSResult{{Name: "app.lab.test", Status: "missing"}, {Name: "db.lab.test", Status: "missing"}}
					if failure == "dns-count" {
						records = nil
					}
					if failure == "dns-name" {
						records[0].Name = "other"
					}
					if failure == "dns-status" {
						records[0].Status = "unknown"
					}
					return json.Unmarshal(mustJSON(records), target)
				}
				if method == "http.batch" {
					if failure == "http-call" {
						return errors.New("unavailable")
					}
					result := []pluginapi.HTTPResponse{{Source: strings.Repeat("a", 64)}, {Source: strings.Repeat("a", 64)}}
					if failure == "http-count" {
						result = nil
					}
					if failure == "http-source" {
						result[0].Source = "other"
					}
					if failure == "http-unavailable" {
						result[0].Error = "request unavailable"
					}
					return json.Unmarshal(mustJSON(result), target)
				}
				return f.call(method, input, target)
			}
			result, err := (backend{call: call}).inventory(options())
			if failure == "http-unavailable" {
				if err != nil || result.Hosts[0].Host.Address != "app.lab.test" {
					t.Fatal(result, err)
				}
			} else if err == nil {
				t.Fatal("broken broker result accepted", failure)
			}
			if len(f.imported) != 0 || len(f.saved) != 0 {
				t.Fatal("failed preview changed state")
			}
		})
	}
}

func TestBatchDiscoveryChunksLargeInventories(t *testing.T) {
	paths := make([]string, 1000)
	for i := range paths {
		paths[i] = fmt.Sprintf("/path/%d", i)
	}
	calls := 0
	b := backend{call: func(method string, input, target any) error {
		if method != "http.batch" {
			t.Fatal(method)
		}
		var request struct {
			Paths []string `json:"paths"`
		}
		_ = json.Unmarshal(mustJSON(input), &request)
		if len(request.Paths) > 128 {
			t.Fatal("unbounded batch")
		}
		calls++
		responses := make([]pluginapi.HTTPResponse, len(request.Paths))
		for i := range responses {
			responses[i].Source = "source"
		}
		return json.Unmarshal(mustJSON(responses), target)
	}}
	result, err := b.networkData(paths, []string{"result"}, "source")
	if err != nil || len(result) != 1000 || calls != 8 {
		t.Fatal(len(result), calls, err)
	}
}

func TestAgentFailurePreservesConfigFallback(t *testing.T) {
	for _, brokerFailure := range []bool{false, true} {
		f := newFixture(t)
		f.inventory = `{"data":[{"id":"qemu/100","vmid":100,"type":"qemu","name":"app","node":"pve1","status":"running"}]}`
		batches := 0
		b := backend{call: func(method string, input, target any) error {
			if method == "dns.lookup" {
				return json.Unmarshal([]byte(`[{"name":"app.lab.test","status":"missing"}]`), target)
			}
			if method != "http.batch" {
				return f.call(method, input, target)
			}
			batches++
			if batches == 2 {
				if brokerFailure {
					return errors.New("batch failed")
				}
				return json.Unmarshal([]byte(`[{"error":"request unavailable"}]`), target)
			}
			return json.Unmarshal(mustJSON([]pluginapi.HTTPResponse{{Source: strings.Repeat("a", 64), Selected: pluginapi.SelectedObject{"agent": json.RawMessage(`"enabled=1"`), "ipconfig0": json.RawMessage(`"ip=192.0.2.7/24"`)}}}), target)
		}}
		result, err := b.inventory(options())
		if brokerFailure {
			if err == nil {
				t.Fatal("broker failure accepted")
			}
		} else if err != nil || result.Hosts[0].Host.Address != "192.0.2.7" || result.Warnings["qemu/100"] == "" {
			t.Fatal("optional agent failure lost config or warning", result, err)
		}
	}
}

func TestPreviewShowsImportAndSkipDecisions(t *testing.T) {
	f := newFixture(t)
	f.existing = map[string]bool{"qemu/100": true}
	data, err := (backend{call: f.call}).execute(request("preview", options()))
	if err != nil {
		t.Fatal(err)
	}
	rows := data["hosts"].([]map[string]string)
	if rows[0]["status"] != "Already exists - skipped" || rows[1]["status"] != "Will import" {
		t.Fatal(rows)
	}
	if f.imported != nil || f.saved != nil || f.report.Version != 0 || f.schedule.Action != "" {
		t.Fatal("matching preview changed state")
	}
	f.saved = mustJSON(options())
	f.files = []pluginapi.FileInfo{{Name: "settings.json"}}
	data, err = (backend{call: f.call}).execute(request("sync", nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range data["hosts"].([]map[string]string) {
		if row["status"] != "Already exists - skipped" {
			t.Fatal("sync did not refresh existing hosts", row)
		}
	}
	for _, failure := range []string{"call", "count"} {
		t.Run(failure, func(t *testing.T) {
			fresh := newFixture(t)
			calls := func(method string, input, target any) error {
				if method == "hosts.match" {
					if failure == "call" {
						return errors.New("private diagnostics")
					}
					return json.Unmarshal([]byte(`[]`), target)
				}
				return fresh.call(method, input, target)
			}
			for _, action := range []string{"preview", "configure"} {
				if _, err := (backend{call: calls}).execute(request(action, options())); err == nil || strings.Contains(err.Error(), "private diagnostics") {
					t.Fatal("failed matching accepted or leaked", action, err)
				}
			}
			if fresh.imported != nil || fresh.saved != nil || fresh.report.Version != 0 || fresh.schedule.Action != "" {
				t.Fatal("failed matching mutated state")
			}
			fresh.saved = mustJSON(options())
			fresh.files = []pluginapi.FileInfo{{Name: "settings.json"}}
			data, err := (backend{call: calls}).execute(request("sync", nil))
			if err != nil || len(fresh.imported) != 2 {
				t.Fatal("preview refresh changed committed sync outcome", err)
			}
			for _, row := range data["hosts"].([]map[string]string) {
				if row["status"] != "Status unavailable" || !strings.Contains(row["status-warning"], "Preview again") {
					t.Fatal("failed refresh claimed a known status", row)
				}
			}
		})
	}
	empty := newFixture(t)
	empty.inventory = `{"data":[]}`
	data, err = (backend{call: empty.call}).execute(request("preview", options()))
	if err != nil || len(data["hosts"].([]map[string]string)) != 0 {
		t.Fatal(data, err)
	}
}

func TestDNSChecksDeduplicateNamesIgnoringCaseAndKeepHostSpelling(t *testing.T) {
	f := newFixture(t)
	f.inventory = `{"data":[{"id":"qemu/100","vmid":100,"type":"qemu","name":"WEB","node":"pve1"},{"id":"lxc/101","vmid":101,"type":"lxc","name":"web.lab.test","node":"pve1"}]}`
	checked := false
	b := backend{call: func(method string, input, target any) error {
		if method != "dns.lookup" {
			return f.call(method, input, target)
		}
		checked = true
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		var request struct {
			Names []string `json:"names"`
		}
		if err := json.Unmarshal(data, &request); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(request.Names, []string{"web.lab.test"}) {
			t.Errorf("DNS names must be unique ignoring case: %v", request.Names)
		}
		return json.Unmarshal([]byte(`[{"name":"web.lab.test","status":"resolved"}]`), target)
	}}
	result, err := b.inventory(settings{Username: "root", Domain: "lab.test", Credential: credentialID, Interval: 15})
	if !checked || err != nil || len(result.Hosts) != 2 {
		t.Fatal("case variants rejected", checked, result, err)
	}
	if result.Hosts[0].Host.Address != "WEB.lab.test" || result.Hosts[1].Host.Address != "web.lab.test" || len(result.Warnings) != 0 || len(result.Unresolved) != 0 {
		t.Fatal("resolved names were rewritten or skipped", result)
	}
}
