package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"piped/pluginapi"
)

const credentialID = "0123456789abcdef0123456789abcdef"
const remoteInventory = `{"data":[{"id":"qemu/100","vmid":100,"type":"qemu","name":"app","node":"pve1","tags":"linux;production","pool":"services"},{"id":"lxc/101","vmid":101,"type":"lxc","name":"db.lab.test","node":"pve1","tags":"linux","pool":"data"},{"id":"qemu/102","vmid":102,"type":"qemu","name":"template","node":"pve1","template":1}]}`

type fixture struct {
	t         *testing.T
	files     []pluginapi.FileInfo
	saved     []byte
	inventory string
	dns       map[string]string
	fail      string
	calls     []string
	imported  []pluginapi.ImportedHost
	existing  map[string]bool
	present   []string
	schedule  pluginapi.Schedule
	report    pluginapi.ActionReport
	targets   []pluginapi.NotificationChoice
}

func (f *fixture) call(method string, input, target any) error {
	f.calls = append(f.calls, method)
	if f.fail == method {
		return errors.New("fixture failure")
	}
	data, err := json.Marshal(input)
	if err != nil {
		f.t.Fatal(err)
	}
	var result any
	switch method {
	case "dns.lookup":
		var request struct {
			Names []string `json:"names"`
		}
		if err := json.Unmarshal(data, &request); err != nil {
			f.t.Fatal(err)
		}
		records := []pluginapi.DNSResult{}
		for _, name := range request.Names {
			records = append(records, pluginapi.DNSResult{Name: name, Status: "resolved"})
		}
		result = records
	case "actions.status":
		result = f.report
	case "notifications.list":
		result = f.targets
	case "actions.configure":
		var options pluginapi.ReportOptions
		if err := json.Unmarshal(data, &options); err != nil {
			f.t.Fatal(err)
		}
		if options.Action != "sync" {
			f.t.Fatal("wrong tracked action", options)
		}
		f.report.TargetID = options.TargetID
		f.report.Version++
		result = f.report
	case "storage.list":
		result = f.files
	case "storage.read":
		result = f.saved
	case "storage.write":
		var value struct {
			Name string `json:"name"`
			Data []byte `json:"data"`
		}
		if err := json.Unmarshal(data, &value); err != nil || value.Name != "settings.json" {
			f.t.Fatal("invalid settings write", err)
		}
		f.saved = value.Data
		f.files = []pluginapi.FileInfo{{Name: "settings.json"}}
	case "credentials.list":
		result = []map[string]string{{"id": credentialID, "name": "Deploy key"}}
	case "http.request":
		var value struct {
			Connection string `json:"connection"`
			Path       string `json:"path"`
		}
		if err := json.Unmarshal(data, &value); err != nil || value.Connection != "proxmox" {
			f.t.Fatal("unbounded connection", err)
		}
		value.Path = strings.TrimPrefix(value.Path, "/api2/json")
		body := f.inventory
		if value.Path != "/cluster/resources?type=vm" {
			search, found := f.dns[value.Path]
			if !found {
				f.t.Fatal("unexpected provider endpoint", value.Path)
			}
			body = `{"data":{"search":` + string(mustJSON(search)) + `}}`
		}
		result = pluginapi.HTTPResponse{Source: strings.Repeat("a", 64), Body: []byte(body)}
	case "schedule.get":
		result = f.schedule
	case "schedule.set":
		if err := json.Unmarshal(data, &f.schedule); err != nil {
			f.t.Fatal(err)
		}
		f.schedule.Version++
	case "hosts.reconcile":
		var value struct {
			CreateOnly bool                     `json:"create_only"`
			Source     string                   `json:"source"`
			Hosts      []pluginapi.ImportedHost `json:"hosts"`
			Present    []string                 `json:"present"`
		}
		if err := json.Unmarshal(data, &value); err != nil || value.Source != strings.Repeat("a", 64) || !value.CreateOnly {
			f.t.Fatal("lost source identity", err)
		}
		f.imported, f.present = value.Hosts, value.Present
		if f.existing == nil {
			f.existing = map[string]bool{}
		}
		for _, host := range value.Hosts {
			f.existing[host.RemoteID] = true
		}
		result = pluginapi.SyncResult{Created: 2, Deleted: 1}
	case "hosts.match":
		var value struct {
			Source     string                    `json:"source"`
			Candidates []pluginapi.HostCandidate `json:"candidates"`
		}
		if err := json.Unmarshal(data, &value); err != nil || value.Source != strings.Repeat("a", 64) {
			f.t.Fatal("invalid host matching request", err)
		}
		matches := make([]bool, len(value.Candidates))
		for index, candidate := range value.Candidates {
			matches[index] = f.existing[candidate.RemoteID]
		}
		result = matches
	default:
		f.t.Fatal("unexpected SDK method", method)
	}
	if target != nil {
		encoded, _ := json.Marshal(result)
		return json.Unmarshal(encoded, target)
	}
	return nil
}

func mustJSON(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}
func newFixture(t *testing.T) *fixture {
	return &fixture{t: t, inventory: remoteInventory, dns: map[string]string{"/nodes/pve1/dns": "lab.test other.test"}}
}
func options() settings { return settings{Username: "deploy", Credential: credentialID, Interval: 15} }
func request(action string, input any) pluginapi.Request {
	return pluginapi.Request{API: 1, Action: action, Input: mustJSON(input)}
}

func TestConnectionChecksSavedProviderAccessWithoutLocalConfigurationOrWrites(t *testing.T) {
	maximumGuests := make([]guest, 1000)
	for index := range maximumGuests {
		maximumGuests[index].Node = "pve1"
	}
	for _, scenario := range []struct {
		name      string
		inventory string
		fail      string
		success   bool
		calls     int
	}{
		{"guests and node DNS", remoteInventory, "", true, 2},
		{"empty inventory", `{"data":[]}`, "", true, 1},
		{"inventory limit", string(mustJSON(map[string]any{"data": maximumGuests})), "", true, 2},
		{"multiple nodes", `{"data":[{"node":"pve1"},{"node":"pve2"},{"node":"pve1"}]}`, "", true, 3},
		{"guest names do not affect connectivity", `{"data":[{"node":"pve1","name":"bad/name"},{"node":"pve1","name":"bad/name"}]}`, "", true, 2},
		{"denied connection", remoteInventory, "http.request", false, 1},
		{"invalid inventory", `{"data":"private provider diagnostics"}`, "", false, 1},
		{"invalid node path", `{"data":[{"node":"../private"}]}`, "", false, 1},
		{"node must be a single label", `{"data":[{"node":"pve1.example.test"}]}`, "", false, 1},
		{"oversized inventory", string(mustJSON(map[string]any{"data": make([]guest, 1001)})), "", false, 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newFixture(t)
			f.dns["/nodes/pve2/dns"] = "second.test"
			f.inventory, f.fail = scenario.inventory, scenario.fail
			f.files = []pluginapi.FileInfo{{Name: "settings.json"}}
			f.saved = []byte("corrupt options must not prevent testing the connection")
			before := append([]byte(nil), f.saved...)
			data, err := (backend{call: f.call}).execute(request("test-connection", map[string]string{"address": "https://untrusted.invalid", "token": "not-an-action-input"}))
			if (err == nil) != scenario.success {
				t.Fatal(data, err)
			}
			if scenario.success && len(data) != 0 {
				t.Fatal("unexpected connection result", data)
			}
			if !scenario.success && (len(data) != 0 || strings.Contains(err.Error(), "private provider diagnostics") || strings.Contains(err.Error(), "fixture failure")) {
				t.Fatal("unsafe connection failure", data, err)
			}
			if len(f.calls) != scenario.calls {
				t.Fatal("unexpected connection calls", f.calls)
			}
			for _, method := range f.calls {
				if method != "http.request" {
					t.Fatal("connection test accessed local state", f.calls)
				}
			}
			if !bytes.Equal(f.saved, before) || f.imported != nil || f.report.Version != 0 || f.schedule.Action != "" {
				t.Fatal("connection test changed local state")
			}
		})
	}
}

func TestConnectionRejectsUnreadableNodeDNS(t *testing.T) {
	f := newFixture(t)
	dnsReached := false
	call := func(method string, input, target any) error {
		encoded, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		if method == "http.request" && bytes.Contains(encoded, []byte("/nodes/pve1/dns")) {
			dnsReached = true
			return errors.New("private DNS permission diagnostics")
		}
		return f.call(method, input, target)
	}
	data, err := (backend{call: call}).execute(request("test-connection", nil))
	if !dnsReached || err == nil || strings.Contains(err.Error(), "private DNS permission diagnostics") || len(data) != 0 || !reflect.DeepEqual(f.calls, []string{"http.request"}) {
		t.Fatal("node DNS access failure was not safely reported", data, err, f.calls)
	}
}

func TestPluginPreviewsDomainAndSyncsVMsAndContainers(t *testing.T) {
	f := newFixture(t)
	b := backend{call: f.call}
	data, err := b.execute(request("status", map[string]any{}))
	if err != nil || data["settings"].(settings).Username != "root" || data["settings"].(settings).Interval != 15 {
		t.Fatal(data, err)
	}
	value := options()
	value.Automatic = true
	data, err = b.execute(request("preview", value))
	if err != nil || data["settings"].(settings).Domain != "lab.test" || len(data["hosts"].([]map[string]string)) != 2 || data["message"] != nil {
		t.Fatal("draft preview failed", data, err)
	}
	if f.saved != nil || f.schedule.Action != "" || f.report.Version != 0 || f.imported != nil {
		t.Fatal("preview saved or applied options")
	}
	data, err = b.execute(request("configure", value))
	if err != nil {
		t.Fatal(err)
	}
	saved := data["settings"].(settings)
	if saved.Domain != "lab.test" || f.schedule.Action != "sync" || f.schedule.IntervalMinutes != 15 || !f.schedule.Enabled || data["message"] != nil {
		t.Fatal(data, f.schedule)
	}
	data, err = b.execute(request("sync", map[string]any{}))
	if err != nil || data["message"] != nil {
		t.Fatal(data, err)
	}
	if len(f.imported) != 2 || len(f.present) != 3 {
		t.Fatal("templates or existence snapshot changed", f.imported, f.present)
	}
	first, second := f.imported[0], f.imported[1]
	if first.RemoteID != "qemu/100" || first.Host.Address != "app.lab.test" || first.Host.Username != "deploy" || first.Host.Port != 22 || first.Host.CredentialID != credentialID || !reflect.DeepEqual(first.Host.Tags, []string{"linux", "production"}) || second.RemoteID != "lxc/101" || second.Host.Address != "db.lab.test" {
		t.Fatal(f.imported)
	}
	// A changed domain is used on the next preview and sync, never appended twice.
	saved.Domain = "custom.test"
	saved.Automatic = false
	if _, err := b.execute(request("configure", saved)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.execute(request("sync", nil)); err != nil || f.imported[0].Host.Address != "app.custom.test" || f.schedule.Enabled {
		t.Fatal(f.imported, err)
	}
}

func TestPluginFiltersKeepFullExistenceSnapshot(t *testing.T) {
	for _, value := range []settings{
		{Username: "root", Credential: credentialID, Interval: 1, Domain: "lab.test", Tags: " production, missing ", Pools: "services"},
		{Username: "root", Credential: credentialID, Interval: 1440, Tags: "linux", Pools: " data "},
		{Username: "root", Credential: credentialID, Interval: 1, Tags: "absent"},
	} {
		f := newFixture(t)
		inventory, err := (backend{call: f.call}).inventory(value)
		source, hosts, present := inventory.Source, inventory.Hosts, inventory.Present
		if err != nil || source != strings.Repeat("a", 64) || len(present) != 3 {
			t.Fatal(hosts, present, err)
		}
		if value.Tags == "absent" && len(hosts) != 0 || value.Tags != "absent" && len(hosts) != 1 {
			t.Fatal(hosts)
		}
	}
}

func TestPluginFailsBeforeHostWritesForInvalidInputOrProviderSnapshot(t *testing.T) {
	invalid := []settings{}
	for _, change := range []func(*settings){func(v *settings) { v.Username = "" }, func(v *settings) { v.Username = "bad\nname" }, func(v *settings) { v.Credential = "invalid" }, func(v *settings) { v.Domain = "https://bad" }, func(v *settings) { v.Interval = 0 }, func(v *settings) { v.Interval = 1441 }} {
		value := options()
		change(&value)
		invalid = append(invalid, value)
	}
	for _, value := range invalid {
		if validate(value) == nil {
			t.Fatal("invalid option accepted", value)
		}
	}
	for _, body := range []string{
		`not-json`, `{}`, `{"data":null}`, `{"data":"wrong-type"}`,
		`{"data":[{"id":"qemu/100","vmid":100,"type":"node","node":"pve1"}]}`,
		`{"data":[{"id":"qemu/100","vmid":100,"type":"qemu","name":"bad/name","node":"pve1"}]}`,
		`{"data":[{"id":"qemu/100","vmid":100,"type":"qemu","name":"app","node":"../pve"}]}`,
		`{"data":[{"id":"qemu/100","vmid":100,"type":"qemu","name":"app","node":"pve1"},{"id":"qemu/100","vmid":100,"type":"qemu","name":"app","node":"pve1"}]}`,
		`{"data":[{"id":"qemu/100","vmid":100,"type":"qemu","name":"app","node":"pve1"},{"id":"lxc/101","vmid":101,"type":"lxc","name":"APP","node":"pve1"}]}`,
	} {
		f := newFixture(t)
		f.inventory = body
		if _, err := (backend{call: f.call}).inventory(options()); err == nil {
			t.Fatal("invalid inventory accepted", body)
		}
		if f.imported != nil {
			t.Fatal("invalid inventory wrote hosts")
		}
	}
	f := newFixture(t)
	many := make([]guest, 1001)
	f.inventory = string(mustJSON(map[string]any{"data": many}))
	if _, err := (backend{call: f.call}).inventory(options()); err == nil {
		t.Fatal("unbounded inventory")
	}
	f = newFixture(t)
	f.dns["/nodes/pve1/dns"] = "bad/domain"
	if _, err := (backend{call: f.call}).inventory(options()); err == nil {
		t.Fatal("invalid DNS domain accepted")
	}
	f = newFixture(t)
	f.dns["/nodes/pve1/dns"] = ""
	if inventory, err := (backend{call: f.call}).inventory(options()); err != nil || inventory.Hosts[0].Host.Address != "app" {
		t.Fatal(inventory.Hosts, err)
	}
}

func TestPluginReportsEveryHostCapabilityFailure(t *testing.T) {
	for _, method := range []string{"storage.list", "credentials.list", "http.request", "storage.write", "schedule.get", "schedule.set", "actions.status", "notifications.list", "actions.configure"} {
		f := newFixture(t)
		f.fail = method
		if _, err := (backend{call: f.call}).execute(request("configure", options())); err == nil {
			t.Fatal("capability failure swallowed", method)
		}
		if f.imported != nil {
			t.Fatal("configuration imported hosts", method)
		}
	}
	f := newFixture(t)
	f.files = []pluginapi.FileInfo{{Name: "settings.json"}}
	f.saved = []byte("bad-json")
	if _, err := (backend{call: f.call}).readSettings(); err == nil {
		t.Fatal("corrupt settings accepted")
	}
	f.saved = mustJSON(options())
	f.fail = "storage.read"
	if _, err := (backend{call: f.call}).readSettings(); err == nil {
		t.Fatal("failed settings read accepted")
	}
	f.fail = "hosts.reconcile"
	if _, err := (backend{call: f.call}).execute(request("sync", nil)); err == nil {
		t.Fatal("failed sync reported success")
	}
	f.fail = ""
	f.saved = mustJSON(settings{})
	if _, err := (backend{call: f.call}).execute(request("sync", nil)); err == nil {
		t.Fatal("unconfigured sync accepted")
	}
	for _, raw := range []json.RawMessage{[]byte(`{"unknown":true}`), []byte(`{"interval":"wrong"}`)} {
		if _, err := (backend{call: f.call}).execute(pluginapi.Request{Action: "configure", Input: raw}); err == nil {
			t.Fatal("malformed configure accepted")
		}
	}
	if _, err := (backend{call: f.call}).execute(request("unknown", nil)); err == nil {
		t.Fatal("unknown action accepted")
	}
}

func TestPluginProtocolReturnsBoundedReadableResults(t *testing.T) {
	for _, input := range []string{`invalid`, `{"api":2}`, `{"api":1,"extra":true}`, `{"api":1} {}`} {
		var output bytes.Buffer
		run(strings.NewReader(input), &output, backend{call: newFixture(t).call})
		var result pluginapi.Result
		if json.Unmarshal(output.Bytes(), &result) != nil || result.Error != "invalid plugin request" {
			t.Fatal(output.String())
		}
	}
	for _, action := range []string{"status", "unknown"} {
		var output bytes.Buffer
		run(bytes.NewReader(mustJSON(request(action, map[string]any{}))), &output, backend{call: newFixture(t).call})
		var result pluginapi.Result
		if json.Unmarshal(output.Bytes(), &result) != nil || result.Data == nil || (action == "status") != (result.Error == "") {
			t.Fatal(output.String())
		}
	}
	// Exercise the actual entry point without ambient runtime host capabilities.
	in, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := in.WriteString(`{"api":1,"action":"status","input":{}}`); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	out, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	previousIn, previousOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = in, out
	defer func() { os.Stdin, os.Stdout = previousIn, previousOut }()
	main()
	data, err := os.ReadFile(out.Name())
	if err != nil || !bytes.Contains(data, []byte("plugin storage is unavailable")) {
		t.Fatal(string(data), err)
	}
}

func TestPluginRejectsFailedDNSAndDiscovery(t *testing.T) {
	f := newFixture(t)
	call := func(method string, input, target any) error {
		if method == "http.request" {
			encoded, _ := json.Marshal(input)
			if bytes.Contains(encoded, []byte("/nodes/")) {
				return errors.New("node offline")
			}
		}
		return f.call(method, input, target)
	}
	if _, err := (backend{call: call}).inventory(options()); err == nil {
		t.Fatal("node DNS failure accepted")
	}
	f.inventory = `{"data":null}`
	if _, err := (backend{call: f.call}).execute(request("configure", options())); err == nil {
		t.Fatal("failed preview saved options")
	}
}

func TestFailedRemoteSyncPreservesLocalInventory(t *testing.T) {
	f := newFixture(t)
	f.files = []pluginapi.FileInfo{{Name: "settings.json"}}
	f.saved = mustJSON(options())
	f.fail = "http.request"
	if _, err := (backend{call: f.call}).execute(request("sync", nil)); err == nil || f.imported != nil {
		t.Fatal("failed remote read applied inventory", err)
	}
}

func TestFailureNotificationOptionsAreExplicitAndValidated(t *testing.T) {
	f := newFixture(t)
	f.targets = []pluginapi.NotificationChoice{{ID: "enabled", Name: "Ops", Enabled: true, Version: 2}, {ID: "disabled", Name: "Disabled", Enabled: false, Version: 1}}
	value := options()
	value.Notification = "enabled"
	if _, err := (backend{call: f.call}).execute(request("configure", value)); err != nil || f.report.TargetID != "enabled" {
		t.Fatal(f.report, err)
	}
	data, err := (backend{call: f.call}).execute(request("status", nil))
	if err != nil || data["settings"].(settings).Notification != "enabled" || len(data["notifications"].([]map[string]string)) != 2 {
		t.Fatal(data, err)
	}
	for _, id := range []string{"disabled", "missing"} {
		value.Notification = id
		if _, err := (backend{call: f.call}).execute(request("configure", value)); err == nil {
			t.Fatal("unreviewed notification enabled", id)
		}
	}
	value.Notification = "none"
	if _, err := (backend{call: f.call}).execute(request("configure", value)); err != nil || f.report.TargetID != "" {
		t.Fatal(f.report, err)
	}
}

func TestInventoryRejectsDomainDataFromAnotherConnectionOrigin(t *testing.T) {
	for _, action := range []string{"preview", "configure", "sync"} {
		t.Run(action, func(t *testing.T) {
			f := newFixture(t)
			value := options()
			if action == "sync" {
				f.saved = mustJSON(value)
				f.files = []pluginapi.FileInfo{{Name: "settings.json"}}
			}
			changedOrigin := false
			b := backend{call: func(method string, input, target any) error {
				if err := f.call(method, input, target); err != nil {
					return err
				}
				if method == "http.request" && bytes.Contains(mustJSON(input), []byte("/nodes/pve1/dns")) {
					response := target.(*pluginapi.HTTPResponse)
					response.Source = strings.Repeat("b", 64)
					response.Body = []byte(`{"data":{"search":"other-origin.test"}}`)
					changedOrigin = true
				}
				return nil
			}}
			if _, err := b.execute(request(action, value)); !errors.Is(err, errInventory) {
				t.Fatal("mixed-origin inventory accepted", err)
			}
			if !changedOrigin {
				t.Fatal("domain-source mismatch was not exercised")
			}
			for _, method := range f.calls {
				if slices.Contains([]string{"actions.configure", "storage.write", "schedule.set", "hosts.reconcile"}, method) {
					t.Fatal("mixed inventory reached a mutation", method)
				}
			}
		})
	}
}
