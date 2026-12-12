package plugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"piped/internal/access"
	"piped/tests/testidentity"
	"reflect"
	"strings"
	"testing"
	"time"

	"piped/internal/notifications"
	"piped/internal/secrets"
	"piped/internal/store"
	"piped/pluginapi"
)

func connectionManifest() Manifest {
	value := manifest()
	value.Capabilities = []string{"http:request", "secrets:read"}
	value.Secrets = []string{"address", "token"}
	value.Connections = []Connection{{ID: "provider", OriginSecret: "address", AuthorizationSecret: "token", AuthorizationPrefix: "Bearer ", Paths: []string{"/inventory", "/nodes/"}}}
	return value
}

func TestHTTPSBrokerPinsOriginPathsAuthenticationAndBounds(t *testing.T) {
	m, db, actor, _ := secretFixture(t, connectionManifest())
	call := &invocation{entry: m.entries[0], actor: actor}
	mode := "ok"
	calls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer provider-token" || r.Header.Get("Accept") != "application/json" {
			t.Error("HTTP broker changed reviewed request", r.Method)
			w.WriteHeader(400)
			return
		}
		switch mode {
		case "redirect":
			w.Header().Set("Location", "https://other.invalid/secret")
			w.WriteHeader(302)
		case "error":
			w.WriteHeader(403)
			_, _ = io.WriteString(w, "private provider diagnostics")
		case "large":
			_, _ = io.WriteString(w, strings.Repeat("x", 128*1024+1))
		default:
			_, _ = io.WriteString(w, `{"data":[{"name":"fixture"}]}`)
		}
	}))
	defer server.Close()
	token := "provider-token"
	address := server.URL
	if _, err := m.SaveSecrets(context.Background(), actor, "fixture", 0, []SecretChange{{Name: "address", Value: &address}, {Name: "token", Value: &token}}); err != nil {
		t.Fatal(err)
	}
	root := x509.NewCertPool()
	root.AddCert(server.Certificate())
	m.httpClient.Transport.(*http.Transport).TLSClientConfig.RootCAs = root
	input := json.RawMessage(`{"connection":"provider","path":"/inventory?type=vm"}`)
	response, err := m.httpRequest(context.Background(), call, input)
	sum := sha256.Sum256([]byte(server.URL))
	if err != nil || string(response.Body) != `{"data":[{"name":"fixture"}]}` || response.Source != hex.EncodeToString(sum[:]) {
		t.Fatal(response, err)
	}
	for _, body := range []string{`{}`, `{"connection":"unknown","path":"/inventory"}`, `{"connection":"provider","path":"/other"}`, `{"connection":"provider","path":"https://other.invalid/inventory"}`, `{"connection":"provider","path":"/nodes/%2e%2e/private"}`, `{"connection":"provider","path":"/nodes/%252e%252e/private"}`, `{"connection":"provider","path":"//other.invalid/inventory"}`, `{"connection":"provider","path":"/inventory","headers":{}}`} {
		before := calls
		if _, err := m.httpRequest(context.Background(), call, json.RawMessage(body)); err == nil || calls != before {
			t.Fatal("unreviewed request reached network", body, err)
		}
	}
	for _, failure := range []string{"redirect", "error", "large"} {
		mode = failure
		if _, err := m.httpRequest(context.Background(), call, input); err == nil || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "private provider") {
			t.Fatal("failed response leaked or was accepted", err)
		}
	}
	// The production transport rejects a certificate until its CA is trusted.
	m.httpClient = httpClient(false)
	if _, err := m.httpRequest(context.Background(), call, input); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
	if err := db.DeleteSession(context.Background(), actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.httpRequest(context.Background(), call, input); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("revoked caller reached connection", err)
	}
}

func TestHTTPOriginAndManifestValidation(t *testing.T) {
	for _, value := range []string{"http://pve:8006", "https://user:pass@pve", "https://pve/path", "https://pve?x=1", "https://pve?", "https://pve#part", "https://%zz", "https:///missing"} {
		if _, err := connectionOrigin([]byte(value)); err == nil {
			t.Fatal("unsafe origin accepted", value)
		}
	}
	if origin, err := connectionOrigin([]byte("https://pve:8006/")); err != nil || origin != "https://pve:8006" {
		t.Fatal(origin, err)
	}
	for _, value := range []string{"/nodes/pve1/dns?x=1", "/inventory"} {
		if !safeHTTPPath(value) {
			t.Fatal(value)
		}
	}
	for _, change := range []func(*Manifest){
		func(m *Manifest) { m.Connections[0].OriginSecret = "missing" },
		func(m *Manifest) { m.Connections[0].AuthorizationPrefix = "bad\r\nHeader:" },
		func(m *Manifest) { m.Connections[0].Paths = []string{"/nodes/../private"} },
		func(m *Manifest) { m.Connections[0].Paths = []string{"/inventory?x=1"} },
		func(m *Manifest) { m.Connections[0].Paths = []string{"/nodes/%2e"} },
		func(m *Manifest) { m.Views[0].Load = "missing" },
		func(m *Manifest) {
			m.Views[0].Components = []Component{{ID: "form", Type: "form", Label: "Choose", Action: "echo", Fields: []Field{{ID: "key", Label: "Key", Type: "select"}}}}
		},
		func(m *Manifest) {
			m.Views[0].Components = []Component{{ID: "form", Type: "form", Label: "Choose", Action: "echo", Fields: []Field{{ID: "key", Label: "Key", Type: "text", Options: "keys"}}}}
		},
	} {
		value := connectionManifest()
		change(&value)
		if value.validate() == nil {
			t.Fatal("invalid integration manifest accepted", value)
		}
	}
	value := connectionManifest()
	value.Views[0].Load = "echo"
	value.Views[0].Components = []Component{{ID: "form", Type: "form", Label: "Choose", Action: "echo", Data: "settings", Fields: []Field{{ID: "key", Label: "Key", Type: "select", Options: "keys"}}}}
	if err := value.validate(); err != nil {
		t.Fatal("valid native form rejected", err)
	}
}

func TestExamplePluginRunsThroughRealWASISandbox(t *testing.T) {
	// Track the source consumed by the nested cross-build in Go's test cache.
	for _, source := range []string{"../../bundled-plugins/proxmox/main.go", "../../bundled-plugins/proxmox/addresses.go"} {
		if _, err := os.ReadFile(source); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	directory := t.TempDir()
	wasm := filepath.Join(directory, "backend.wasm")
	build := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-o", wasm, "../../bundled-plugins/proxmox")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatal(string(output), err)
	}
	code, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	manifestData, err := os.ReadFile("../../bundled-plugins/proxmox/package/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	data := makeArchive(t, map[string][]byte{"manifest.json": manifestData, "backend.wasm": code})
	sum := sha256.Sum256(data)
	if err := os.WriteFile(filepath.Join(directory, "proxmox.piped-plugin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "data", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	user, err := db.InitAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSession(ctx, user, "session", time.Now().Unix(), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	actor := access.Authenticated(user, access.SessionIdentity{Hash: "session"})
	vault, _ := secrets.New(bytes.Repeat([]byte{41}, 32))
	m, err := New(ctx, Config{Directory: directory, DataDirectory: filepath.Join(t.TempDir(), "storage"), Approvals: map[string]string{"proxmox": hex.EncodeToString(sum[:])}, Store: db, Vault: vault, Authorize: db.Authorize})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.lookupIP = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
	}
	credential := "0123456789abcdef0123456789abcdef"
	if _, err := db.CreateCredential(ctx, actor, store.Credential{ID: credential, Name: "SSH key", Algorithm: "ssh-ed25519", PublicKey: "public", Fingerprint: "fingerprint"}, vault.Seal("credential:"+credential+":secret", []byte("fixture"))); err != nil {
		t.Fatal(err)
	}
	inventory := `{"data":[{"id":"qemu/100","vmid":100,"type":"qemu","name":"app","node":"pve1","tags":"linux;production"},{"id":"lxc/101","vmid":101,"type":"lxc","name":"db","node":"pve1","tags":"linux"}]}`
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "PVEAPIToken=admin@pve!piped=fixture-token" {
			t.Error("example did not use the protected connection")
			w.WriteHeader(400)
			return
		}
		if r.URL.Path == "/api2/json/cluster/resources" {
			_, _ = io.WriteString(w, inventory)
			return
		}
		if r.URL.Path != "/api2/json/nodes/pve1/dns" {
			t.Error("unexpected provider URL", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"search":"lab.test"}}`)
	}))
	defer server.Close()
	// The operator explicitly enables the approved exception for this fixture.
	address, username, token := server.URL, "admin@pve!piped", "fixture-token"
	draftConnection := []SecretChange{{Name: "address", Value: &address}, {Name: "token-username", Value: &username}, {Name: "api-token", Value: &token}}
	previewed, err := m.PreviewConnection(ctx, actor, "proxmox", "preview", json.RawMessage(`{"username":"deploy","domain":"","credential":"`+credential+`","tags":"","pools":"","automatic":true,"interval":15,"notification":"none"}`), 0, ConnectionChanges{Secrets: draftConnection, VerifyCertificates: map[string]bool{"proxmox": false}})
	if err != nil || previewed.Error != "" || !bytes.Contains(previewed.Data["settings"], []byte(`"domain":"lab.test"`)) {
		t.Fatal("unsaved Proxmox preview failed", previewed, err)
	}
	if files, err := storageNames(m.entries[0].storage); err != nil || len(files) != 0 {
		t.Fatal("preview saved import options", files, err)
	}
	if err := m.TestConnectionDraft(ctx, actor, "proxmox", 0, ConnectionChanges{Secrets: draftConnection, VerifyCertificates: map[string]bool{"proxmox": false}}); err != nil {
		t.Fatal("unsaved Proxmox connection failed", err)
	}
	if metadata, err := m.SecretMetadata(ctx, actor, "proxmox"); err != nil || metadata.Version != 0 || len(metadata.Names) != 0 {
		t.Fatal("Proxmox test saved connection drafts", metadata, err)
	}
	if _, err := m.SaveConnection(ctx, actor, "proxmox", 0, ConnectionChanges{Secrets: []SecretChange{{Name: "address", Value: &address}, {Name: "token-username", Value: &username}, {Name: "api-token", Value: &token}}, VerifyCertificates: map[string]bool{"proxmox": false}}); err != nil {
		t.Fatal(err)
	}
	invoke := func(action string, input string) Result {
		t.Helper()
		result, err := m.Invoke(ctx, actor, "proxmox", action, json.RawMessage(input))
		if err != nil || result.Error != "" {
			t.Fatal(action, result, err)
		}
		encoded, _ := json.Marshal(result)
		if bytes.Contains(encoded, []byte(token)) || bytes.Contains(encoded, []byte(username)) || bytes.Contains(encoded, []byte(address)) {
			t.Fatal("connection secrets returned to guest output")
		}
		return result
	}
	notificationService, err := notifications.New(ctx, db, vault)
	if err != nil {
		t.Fatal(err)
	}
	deliveries := make(chan string, 4)
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		deliveries <- string(body)
		w.WriteHeader(204)
	}))
	defer webhook.Close()
	target, err := db.SaveNotificationTarget(ctx, actor, store.NotificationTarget{ID: "failure-hook", Name: "Ops", Type: "webhook", Method: "POST", ContentType: "text/plain", Body: "$job/$host/$status/$output:1", Enabled: true, Endpoint: &store.NotificationEndpoint{URL: webhook.URL}}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.config.Notify = notificationService.NotifyPlugin
	initial := invoke("status", `{}`)
	if !bytes.Contains(initial.Data["credentials"], []byte(credential)) {
		t.Fatal("missing credential selection", initial)
	}
	if err := m.TestConnection(ctx, actor, "proxmox", 1, nil); err != nil {
		t.Fatal("saved sandbox connection failed", err)
	}
	if hosts, err := db.Hosts(ctx, actor); err != nil || len(hosts) != 0 {
		t.Fatal("connection test changed hosts", hosts, err)
	}
	validInventory := inventory
	inventory = `{"data":"private provider diagnostics"}`
	if err := m.TestConnection(ctx, actor, "proxmox", 1, nil); err == nil || strings.Contains(err.Error(), "private provider diagnostics") {
		t.Fatal("unsafe sandbox connection failure", err)
	}
	inventory = validInventory
	if report, err := m.ActionStatus(ctx, actor, "proxmox", "sync"); err != nil || report.State != "never" || report.StartedAt != 0 {
		t.Fatal("connection test changed last-sync status", report, err)
	}
	invoke("configure", `{"username":"deploy","domain":"","credential":"`+credential+`","tags":"","pools":"","automatic":true,"interval":15,"notification":"`+target.ID+`"}`)
	result := invoke("sync", `{}`)
	if result.Data["message"] != nil {
		t.Fatal("sync must use the persisted last-sync status instead of a success message", result)
	}
	hosts, err := db.Hosts(ctx, actor)
	if err != nil || len(hosts) != 2 || hosts[0].Address != "app.lab.test" || hosts[1].Address != "db.lab.test" || len(hosts[0].Tags) != 2 {
		t.Fatal(hosts, err)
	}
	local := hosts[0]
	local.Name, local.Address, local.Username, local.Port = "Local app", "192.0.2.50", "operator", 2222
	local.Tags = []string{"local"}
	local, err = db.SaveHost(ctx, actor, local, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	schedule, err := db.PluginSchedule(ctx, actor, "proxmox")
	if err != nil || !schedule.Enabled {
		t.Fatal(schedule, err)
	}
	inventory = `{"data":[{"id":"qemu/100","vmid":100,"type":"qemu","name":"renamed","node":"pve1","tags":"linux"}]}`
	m.runSchedules(time.Unix(schedule.NextRun, 0))
	hosts, err = db.Hosts(ctx, actor)
	if err != nil || len(hosts) != 1 || !reflect.DeepEqual(hosts[0], local) {
		t.Fatal("scheduled WASI sync failed", hosts, err)
	}
	select {
	case body := <-deliveries:
		t.Fatal("successful sync notified", body)
	default:
	}
	// A second, non-clustered server reuses VM ID 100 but has independent
	// credentials, defaults, inventory ownership, schedule and execution status.
	branchInventory := `{"data":[{"id":"qemu/100","vmid":100,"type":"qemu","name":"branch","node":"branch-node","tags":"remote"}]}`
	branch := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "PVEAPIToken=branch@pve!piped=branch-token" {
			t.Error("connection crossed server configurations")
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/api2/json/cluster/resources":
			_, _ = io.WriteString(w, branchInventory)
		case "/api2/json/nodes/branch-node/dns":
			_, _ = io.WriteString(w, `{"data":{"search":"remote.test"}}`)
		default:
			t.Error("unexpected branch path", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer branch.Close()
	configuration, err := m.CreateConfiguration(ctx, actor, "proxmox", "Branch")
	if err != nil {
		t.Fatal(err)
	}
	branchID := configuration.ConfigurationID
	branchAddress, branchUser, branchToken := branch.URL, "branch@pve!piped", "branch-token"
	if _, err := m.SaveConnection(ctx, actor, branchID, 0, ConnectionChanges{Secrets: []SecretChange{{Name: "address", Value: &branchAddress}, {Name: "token-username", Value: &branchUser}, {Name: "api-token", Value: &branchToken}}, VerifyCertificates: map[string]bool{"proxmox": false}}); err != nil {
		t.Fatal(err)
	}
	branchOptions := json.RawMessage(`{"username":"branch-user","domain":"","credential":"` + credential + `","tags":"","pools":"","automatic":true,"interval":30,"notification":"` + target.ID + `"}`)
	if result, err := m.Invoke(ctx, actor, branchID, "configure", branchOptions); err != nil || result.Error != "" {
		t.Fatal(result, err)
	}
	if result, err := m.Invoke(ctx, actor, branchID, "sync", json.RawMessage(`{}`)); err != nil || result.Error != "" {
		t.Fatal(result, err)
	}
	hosts, err = db.Hosts(ctx, actor)
	if err != nil || len(hosts) != 2 {
		t.Fatal("overlapping VM IDs lost a host", hosts, err)
	}
	var branchFound bool
	for _, host := range hosts {
		if host.Name == "branch" {
			branchFound = host.Address == "branch.remote.test" && host.Username == "branch-user"
		}
		if host.ID == local.ID && !reflect.DeepEqual(host, local) {
			t.Fatal("branch overwrote original host")
		}
	}
	if !branchFound {
		t.Fatal("branch defaults were not isolated")
	}
	branchSchedule, err := db.PluginSchedule(ctx, actor, "proxmox")
	if err != nil || !branchSchedule.Enabled || branchSchedule.IntervalMinutes != 30 {
		t.Fatal(branchSchedule, err)
	}
	originalSchedule, err := db.PluginSchedule(ctx, actor, "proxmox")
	if err != nil || originalSchedule.IntervalMinutes != 30 {
		t.Fatal("shared schedule was not updated", originalSchedule, err)
	}
	branchInventory = `{"data":"unavailable"}`
	if result, err := m.Invoke(ctx, actor, branchID, "sync", json.RawMessage(`{}`)); err != nil || result.Error == "" {
		t.Fatal("branch failure accepted", result, err)
	}
	if report, err := m.ActionStatus(ctx, actor, "proxmox", "sync"); err != nil || report.State != "succeeded" {
		t.Fatal("branch failure changed original status", report, err)
	}
	select {
	case body := <-deliveries:
		if body != "Proxmox sync/"+branchAddress+"/failed/Plugin action failed; open the plugin for details." {
			t.Fatal("shared notification lost branch endpoint", body)
		}
	case <-time.After(time.Second):
		t.Fatal("shared failure target did not notify for branch")
	}
	branchInventory = `{"data":[]}`
	if result, err := m.Invoke(ctx, actor, branchID, "sync", json.RawMessage(`{}`)); err != nil || result.Error != "" {
		t.Fatal(result, err)
	}
	hosts, err = db.Hosts(ctx, actor)
	if err != nil || len(hosts) != 1 || !reflect.DeepEqual(hosts[0], local) {
		t.Fatal("branch deletion crossed inventory ownership", hosts, err)
	}
	inventory = `{"data":"private provider diagnostics"}`
	failed, err := m.Invoke(ctx, actor, "proxmox", "sync", json.RawMessage(`{}`))
	if err != nil || failed.Error == "" {
		t.Fatal(failed, err)
	}
	schedule, err = db.PluginSchedule(ctx, actor, "proxmox")
	if err != nil {
		t.Fatal(err)
	}
	m.runSchedules(time.Unix(schedule.NextRun, 0))
	if report, err := m.ActionStatus(ctx, actor, branchID, "sync"); err != nil || report.State != "succeeded" {
		t.Fatal("a failed endpoint prevented the other server from syncing", report, err)
	}
	for i := 0; i < 2; i++ {
		select {
		case body := <-deliveries:
			if body != "Proxmox sync/"+address+"/failed/Plugin action failed; open the plugin for details." {
				t.Fatal("unsafe failure payload", body)
			}
		case <-time.After(time.Second):
			t.Fatal("manual or automatic failure did not notify")
		}
	}
	report, err := m.ActionStatus(ctx, actor, "proxmox", "sync")
	if err != nil || report.State != "failed" || report.StartedAt == 0 || report.FinishedAt == 0 {
		t.Fatal(report, err)
	}
	m.StartScheduler()
	m.StartScheduler()
	m.Close()
	m.StartScheduler()
	m.runSchedules(time.Now())
}

func TestNewSDKMethodsFailClosedOutsideWASI(t *testing.T) {
	if _, err := pluginapi.LookupHosts([]string{"fixture.test"}); err == nil {
		t.Fatal("native DNS access")
	}
	if _, err := pluginapi.GetMany("provider", []string{"/inventory"}, nil, []string{"value"}); err == nil {
		t.Fatal("native batch access")
	}
	if _, err := pluginapi.GetActionReport("sync"); err == nil {
		t.Fatal("native report read")
	}
	if _, err := pluginapi.ConfigureActionReport(pluginapi.ReportOptions{}); err == nil {
		t.Fatal("native report write")
	}
	if _, err := pluginapi.ListNotificationTargets(); err == nil {
		t.Fatal("native notifications read")
	}
	if _, err := pluginapi.Get("provider", "/inventory"); err == nil {
		t.Fatal("native network access")
	}
	if _, err := pluginapi.GetSchedule(); err == nil {
		t.Fatal("native schedule read")
	}
	if _, err := pluginapi.SetSchedule(pluginapi.Schedule{}); err == nil {
		t.Fatal("native schedule write")
	}
	if _, err := pluginapi.MatchHosts("source", nil); err == nil {
		t.Fatal("native host match")
	}

	if _, err := pluginapi.ReconcileHosts("source", nil, nil, false); err == nil {
		t.Fatal("native inventory write")
	}
}

func TestInventoryAndScheduleCapabilitiesValidateBeforeMutation(t *testing.T) {
	m, _, actor, _ := secretFixture(t, manifest())
	call := &invocation{entry: m.entries[0], actor: actor}
	call.entry.Manifest.Capabilities = []string{"hosts:read", "hosts:write", "schedule:write"}
	source := strings.Repeat("a", 64)
	valid := map[string]any{"source": source, "hosts": []any{map[string]any{"remote_id": "qemu/100", "host": map[string]any{"name": "app", "address": "app.test", "port": 22, "username": "root", "credential_id": "0123456789abcdef0123456789abcdef", "tags": []string{"linux"}}}}, "present": []string{"qemu/100"}}
	encode := func(value any) json.RawMessage {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	for _, input := range []json.RawMessage{
		[]byte(`invalid`), []byte(`{"unknown":true}`), encode(map[string]any{"source": "invalid"}),
		encode(map[string]any{"source": source, "present": []string{"duplicate", "duplicate"}}),
		encode(map[string]any{"source": source, "present": []string{"bad\nrecord"}}),
		encode(map[string]any{"source": source, "hosts": make([]pluginapi.ImportedHost, 1001)}),
		encode(map[string]any{"source": source, "present": make([]string, 1001)}),
		encode(map[string]any{"source": source, "present": []string{}, "hosts": valid["hosts"]}),
		encode(map[string]any{"source": source, "present": valid["present"], "hosts": append(valid["hosts"].([]any), valid["hosts"].([]any)...)}),
	} {
		if _, err := m.reconcileHosts(context.Background(), call, input); err == nil {
			t.Fatal("invalid inventory accepted", string(input))
		}
	}
	for _, fields := range []map[string]any{
		{"name": "app", "address": "bad/path", "port": 22, "username": "root", "credential_id": "0123456789abcdef0123456789abcdef"},
		{"name": "app", "address": "app.test", "port": 22, "username": "root"},
		{"id": "manually-owned", "name": "app", "address": "app.test", "port": 22, "username": "root", "credential_id": "0123456789abcdef0123456789abcdef"},
	} {
		input := map[string]any{"source": source, "present": []string{"qemu/100"}, "hosts": []any{map[string]any{"remote_id": "qemu/100", "host": fields}}}
		if _, err := m.reconcileHosts(context.Background(), call, encode(input)); err == nil {
			t.Fatal("invalid host accepted", fields)
		}
	}
	for _, input := range []string{`invalid`, `{"action":"missing","interval_minutes":1}`, `{"action":"echo","interval_minutes":0}`, `{"action":"echo","interval_minutes":1441}`, `{"action":"echo","interval_minutes":1,"version":-1}`} {
		if _, err := m.scheduleCall(context.Background(), call, "schedule.set", []byte(input)); err == nil {
			t.Fatal("invalid schedule accepted", input)
		}
	}
	if _, err := m.scheduleCall(context.Background(), call, "schedule.get", []byte(`{"unknown":true}`)); err == nil {
		t.Fatal("unknown schedule field accepted")
	}
	if _, err := m.listCredentials(context.Background(), call, []byte(`{"unknown":true}`)); err == nil {
		t.Fatal("invalid credential request accepted")
	}
	m.config.Store = nil
	if _, err := m.scheduleCall(context.Background(), call, "schedule.get", []byte(`{}`)); err == nil {
		t.Fatal("schedule without storage")
	}
	if _, err := m.listCredentials(context.Background(), call, []byte(`{}`)); err == nil {
		t.Fatal("credential request without storage")
	}
	if _, err := m.reconcileHosts(context.Background(), call, encode(valid)); err == nil {
		t.Fatal("inventory request without storage")
	}
}

func TestSchedulerLoopHandlesTicksAndCancellation(t *testing.T) {
	m, _, _, _ := secretFixture(t, manifest())
	ticks := make(chan time.Time)
	done := make(chan struct{})
	go func() { defer close(done); m.scheduleLoop(ticks, time.Now) }()
	ticks <- time.Now()
	m.cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduler did not stop")
	}
	m.StartScheduler()
	m.Close()
}

func TestConnectionSecretFailuresNeverReachTransport(t *testing.T) {
	for _, tc := range []struct {
		name, origin, token       string
		removeOrigin, removeToken bool
	}{
		{name: "missing origin", removeOrigin: true, token: "token"},
		{name: "invalid origin", origin: "http://pve:8006", token: "token"},
		{name: "missing token", origin: "https://pve:8006", removeToken: true},
		{name: "invalid header", origin: "https://pve:8006", token: "token\r\nInjected: true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, actor, _ := secretFixture(t, connectionManifest())
			changes := []SecretChange{}
			if !tc.removeOrigin {
				value := tc.origin
				changes = append(changes, SecretChange{Name: "address", Value: &value})
			}
			if !tc.removeToken {
				value := tc.token
				changes = append(changes, SecretChange{Name: "token", Value: &value})
			}
			if _, err := m.SaveSecrets(context.Background(), actor, "fixture", 0, changes); err != nil {
				t.Fatal(err)
			}
			call := &invocation{entry: m.entries[0], actor: actor}
			if _, err := m.httpRequest(context.Background(), call, []byte(`{"connection":"provider","path":"/inventory"}`)); err == nil {
				t.Fatal("unsafe connection accepted")
			}
		})
	}
	if _, err := fetchHTTP(context.Background(), httpClient(false), "https://%zz", "Bearer token"); err == nil {
		t.Fatal("malformed transport address accepted")
	}
}

func TestHTTPSBrokerRechecksAuthorityAfterRemoteResponse(t *testing.T) {
	m, db, actor, _ := secretFixture(t, connectionManifest())
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := db.DeleteSession(context.Background(), actor.SessionHash()); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	m.httpClient.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
	address, token := server.URL, "token"
	if _, err := m.SaveSecrets(context.Background(), actor, "fixture", 0, []SecretChange{{Name: "address", Value: &address}, {Name: "token", Value: &token}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.httpRequest(context.Background(), &invocation{entry: m.entries[0], actor: actor}, []byte(`{"connection":"provider","path":"/inventory"}`)); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("revoked caller received remote data", err)
	}
}

func TestScheduledActorsCannotInvokeAnotherPackageActionOrArchive(t *testing.T) {
	m, db, actor, _ := secretFixture(t, manifest())
	ctx := context.Background()
	schedule, err := db.SavePluginSchedule(ctx, actor, "fixture", m.entries[0].SHA256, store.PluginSchedule{Action: "echo", IntervalMinutes: 1, Enabled: true}, []string{store.ScopePluginsInvoke})
	if err != nil {
		t.Fatal(err)
	}
	scheduled, err := db.ClaimPluginSchedule(ctx, "fixture", m.entries[0].SHA256, time.Unix(schedule.NextRun, 0))
	if err != nil || scheduled.Schedule().Configuration == "" {
		t.Fatal(scheduled, err)
	}
	for _, pair := range [][2]string{{"other", "echo"}, {"fixture", "inspect"}} {
		if _, err := m.Invoke(ctx, scheduled, pair[0], pair[1], []byte(`{}`)); !errors.Is(err, store.ErrForbidden) {
			t.Fatal("scheduled authority crossed package/action boundary", err)
		}
	}
	m.entries[0].SHA256 = strings.Repeat("b", 64)
	if _, err := m.Invoke(ctx, scheduled, "fixture", "echo", []byte(`{}`)); err == nil {
		t.Fatal("scheduled authority crossed archive approval")
	}
}

func TestScheduledPluginStateRequiresDelegatedAuthority(t *testing.T) {
	ctx := context.Background()
	m, call, _, _ := streamFixture(t)
	call.entry.Manifest.Capabilities = append(call.entry.Manifest.Capabilities, "schedule:write", "hosts:read", "hosts:write", "credentials:read", "secrets:read")
	allowed := map[string]bool{}
	m.config.Authorize = func(_ context.Context, _ store.Actor, scope string) error {
		if allowed[scope] {
			return nil
		}
		return store.ErrForbidden
	}
	allowed[store.ScopePluginsInvoke] = true
	input := json.RawMessage(`{"name":"settings.json","data":"c2FmZQ=="}`)
	if _, err := m.storageCall(ctx, call, "storage.write", input); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("invoke-only key changed scheduled configuration", err)
	}
	allowed[store.ScopePluginsWrite] = true
	if _, err := m.storageCall(ctx, call, "storage.write", input); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("key delegated scopes it did not own", err)
	}
	for _, scope := range []string{store.ScopeHostsRead, store.ScopeHostsWrite, store.ScopeCredentialsRead, store.ScopePluginsSecrets} {
		allowed[scope] = true
	}
	if _, err := m.storageCall(ctx, call, "storage.write", input); err != nil {
		t.Fatal("authorized configuration write denied", err)
	}
	delete(allowed, store.ScopeHostsWrite)
	for _, method := range []string{"storage.write", "storage.delete", "storage.open-write", "storage.commit-write"} {
		if _, err := m.storageCall(ctx, call, method, input); !errors.Is(err, store.ErrForbidden) {
			t.Fatal("revoked configuration mutation accepted", method, err)
		}
	}
	if _, err := m.storageCall(ctx, call, "storage.read", []byte(`{"name":"settings.json"}`)); err != nil {
		t.Fatal("read-only state access changed", err)
	}
	data, err := os.ReadFile(filepath.Join(m.config.DataDirectory, "fixture", "settings.json"))
	if err != nil || string(data) != "safe" {
		t.Fatal("rejected mutations changed scheduled state", err)
	}
	// A scheduled actor may maintain its files using the existing delegated scopes,
	// without gaining permission to configure another schedule.
	allowed[store.ScopeHostsWrite] = true
	delete(allowed, store.ScopePluginsWrite)
	call.actor.Identity = access.ScheduleIdentity{Configuration: "fixture"}
	if _, err := m.storageCall(ctx, call, "storage.write", input); err != nil {
		t.Fatal("scheduled state maintenance denied", err)
	}
}

func TestScheduledPluginSecretsRequireDelegatedAuthority(t *testing.T) {
	mft := connectionManifest()
	mft.Capabilities = append(mft.Capabilities, "schedule:write", "hosts:write")
	m, db, actor, _ := secretFixture(t, mft)
	ctx := context.Background()
	key := store.APIKey{ID: "configuration-key", UserID: actor.ID, Name: "Restricted configuration", Scopes: []string{store.ScopePluginsWrite}, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := store.CreateLocalAPIKey(ctx, db, testidentity.Account(t, db, actor.User), key, "configuration-hash"); err != nil {
		t.Fatal(err)
	}
	restricted, err := db.ResolveAPIKey(ctx, "configuration-hash", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	token := "fixture-new-token"
	if _, err := m.SaveSecrets(ctx, restricted, "fixture", 0, []SecretChange{{Name: "token", Value: &token}}); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("restricted key changed scheduled connection", err)
	}
	metadata, err := m.SecretMetadata(ctx, actor, "fixture")
	if err != nil || metadata.Version != 0 || len(metadata.Names) != 0 {
		t.Fatal("rejected configuration changed secrets", metadata, err)
	}
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "token", Value: &token}}); err != nil {
		t.Fatal("administrator configuration denied", err)
	}
}

func TestBrokerAssemblesSeparateTokenIdentityAndValueOnlyInsideHost(t *testing.T) {
	mft := connectionManifest()
	mft.Secrets = append(mft.Secrets, "token-username")
	mft.Connections[0].AuthorizationUsernameSecret = "token-username"
	mft.Connections[0].AuthorizationSeparator = "="
	mft.Connections[0].AuthorizationPrefix = "PVEAPIToken="
	m, _, actor, _ := secretFixture(t, mft)
	received := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received++
		largest := strings.Repeat("p", 128) + strings.Repeat("u", 4096) + strings.Repeat("=", 16) + strings.Repeat("t", 4096)
		if r.Header.Get("Authorization") != "PVEAPIToken=reader@pve!inventory=fixture-token" && r.Header.Get("Authorization") != largest {
			t.Error("incorrect token authorization")
			w.WriteHeader(401)
			return
		}
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	m.httpClient.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
	address, username, token := server.URL, "reader@pve!inventory", "fixture-token"
	ctx := context.Background()
	metadata, err := m.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "address", Value: &address}, {Name: "token", Value: &token}})
	if err != nil {
		t.Fatal(err)
	}
	call := &invocation{entry: m.entries[0], actor: actor}
	input := json.RawMessage(`{"connection":"provider","path":"/inventory"}`)
	if _, err := m.httpRequest(ctx, call, input); err == nil || received != 0 {
		t.Fatal("missing token identity reached network", err, received)
	}
	metadata, err = m.SaveSecrets(ctx, actor, "fixture", metadata.Version, []SecretChange{{Name: "token-username", Value: &username}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := m.httpRequest(ctx, call, input)
	if err != nil || received != 1 || string(result.Body) != `{"data":[]}` {
		t.Fatal(result, err, received)
	}
	encoded, _ := json.Marshal(result)
	for _, private := range []string{address, username, token} {
		if bytes.Contains(encoded, []byte(private)) {
			t.Fatal("connection secret exposed in broker response")
		}
	}
	injected := "reader\r\nInjected: true"
	if _, err := m.SaveSecrets(ctx, actor, "fixture", metadata.Version, []SecretChange{{Name: "token-username", Value: &injected}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.httpRequest(ctx, call, input); err == nil || strings.Contains(err.Error(), injected) || received != 1 {
		t.Fatal("header injection reached transport or leaked", err, received)
	}
	metadata, err = m.SecretMetadata(ctx, actor, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	username, token = strings.Repeat("u", 4096), strings.Repeat("t", 4096)
	if _, err := m.SaveSecrets(ctx, actor, "fixture", metadata.Version, []SecretChange{{Name: "token-username", Value: &username}, {Name: "token", Value: &token}}); err != nil {
		t.Fatal(err)
	}
	call.entry.Manifest.Connections[0].AuthorizationPrefix = strings.Repeat("p", 128)
	call.entry.Manifest.Connections[0].AuthorizationSeparator = strings.Repeat("=", 16)
	if _, err := m.httpRequest(ctx, call, input); err != nil || received != 2 {
		t.Fatal("maximum supported header rejected", err, received)
	}
	call.entry.Manifest.Connections[0].AuthorizationPrefix += "p"
	if _, err := m.httpRequest(ctx, call, input); err == nil || received != 2 {
		t.Fatal("oversized header reached transport", err, received)
	}
	for _, change := range []func(*Manifest){
		func(value *Manifest) { value.Connections[0].AuthorizationUsernameSecret = "missing" },
		func(value *Manifest) { value.Connections[0].AuthorizationUsernameSecret = "address" },
		func(value *Manifest) { value.Connections[0].AuthorizationUsernameSecret = "token" },
		func(value *Manifest) { value.Connections[0].AuthorizationSeparator = "" },
		func(value *Manifest) { value.Connections[0].AuthorizationSeparator = "\r\n" },
		func(value *Manifest) { value.Connections[0].AuthorizationSeparator = strings.Repeat("=", 17) },
		func(value *Manifest) { value.Connections[0].AuthorizationUsernameSecret = "" },
	} {
		value := mft
		value.Connections = append([]Connection(nil), mft.Connections...)
		change(&value)
		if value.validate() == nil {
			t.Fatal("invalid token identity declaration accepted")
		}
	}
}

func TestSecretPlaceholdersAreBoundedPublicManifestMetadata(t *testing.T) {
	value := connectionManifest()
	value.SecretPlaceholders = map[string]string{"address": strings.Repeat("x", 256)}
	if err := value.validate(); err != nil {
		t.Fatal(err)
	}
	for _, placeholders := range []map[string]string{
		{"missing": "example"}, {"address": ""}, {"address": "example\nvalue"}, {"address": strings.Repeat("x", 257)},
	} {
		value.SecretPlaceholders = placeholders
		if value.validate() == nil {
			t.Fatal("invalid placeholder metadata accepted")
		}
	}
}

func TestScheduledSecretWritesEnforceDelegationInsideStorage(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		t.Run(fmt.Sprint(scheduled), func(t *testing.T) {
			manifest := connectionManifest()
			if scheduled {
				manifest.Capabilities = append(manifest.Capabilities, "schedule:write", "hosts:write")
			}
			m, db, owner, _ := secretFixture(t, manifest)
			ctx := context.Background()
			key := store.APIKey{ID: "narrowed-key", UserID: owner.ID, Name: "Narrowed", Scopes: []string{store.ScopePluginsWrite}, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}
			if err := store.CreateLocalAPIKey(ctx, db, testidentity.Account(t, db, owner.User), key, "narrowed-hash"); err != nil {
				t.Fatal(err)
			}
			caller, err := db.ResolveAPIKey(ctx, "narrowed-hash", time.Now().Unix())
			if err != nil {
				t.Fatal(err)
			}
			// Model a completed manager preflight followed by narrower persisted rights.
			// Storage must make its own fresh decision instead of trusting that preflight.
			m.config.Authorize = func(context.Context, store.Actor, string) error { return nil }
			token := "replacement-token"
			_, err = m.SaveSecrets(ctx, caller, "fixture", 0, []SecretChange{{Name: "token", Value: &token}})
			if scheduled && !errors.Is(err, store.ErrForbidden) {
				t.Fatal("narrowed key changed delegated configuration", err)
			}
			if !scheduled && err != nil {
				t.Fatal("ordinary secret-write authority changed", err)
			}
			metadata, err := db.PluginSecretMetadata(ctx, owner, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			if scheduled && (metadata.Version != 0 || len(metadata.Names) != 0) {
				t.Fatal("rejected update changed secrets", metadata)
			}
			if !scheduled && (metadata.Version != 1 || len(metadata.Names) != 1) {
				t.Fatal("ordinary secret write did not persist", metadata)
			}
		})
	}
}

func TestSchedulerUsesCurrentTimeInsteadOfDelayedTicks(t *testing.T) {
	ctx := context.Background()
	mft := manifest()
	mft.Capabilities = []string{"schedule:write"}
	mft.Reports = []string{"echo"}
	m, db, actor, _ := secretFixture(t, mft)
	schedule, err := db.SavePluginSchedule(ctx, actor, "fixture", m.entries[0].SHA256, store.PluginSchedule{Action: "echo", Enabled: true, IntervalMinutes: 1}, []string{store.ScopePluginsInvoke})
	if err != nil {
		t.Fatal(err)
	}
	due := time.Unix(schedule.NextRun, 0)
	current := due.Add(2 * time.Minute)
	ticks, done := make(chan time.Time), make(chan struct{})
	go func() { defer close(done); m.scheduleLoop(ticks, func() time.Time { return current }) }()
	defer func() { m.cancel(); <-done }()
	ticks <- due
	deadline := time.Now().Add(5 * time.Second)
	for {
		saved, err := db.PluginSchedule(ctx, actor, "fixture")
		if err != nil {
			t.Fatal(err)
		}
		if saved.NextRun != schedule.NextRun {
			if saved.NextRun != current.Add(time.Minute).Unix() {
				t.Error("delayed timer replayed an expired slot instead of using current time", saved.NextRun)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("scheduler did not process timer signal")
		}
		time.Sleep(time.Millisecond)
	}
	m.cancel()
	<-done
	report, err := db.PluginReport(ctx, actor, "fixture", "fixture", "echo")
	if err != nil || report.State != "never" {
		t.Fatal("missed action was replayed", report, err)
	}
}
