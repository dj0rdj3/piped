package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"piped/internal/store"
	"piped/pluginapi"
)

func TestNamedConfigurationsReuseApprovedSandboxAndIsolateSecrets(t *testing.T) {
	ctx := context.Background()
	mft := connectionManifest()
	mft.Configurations = true
	mft.Actions = append(mft.Actions, "secret", "files")
	mft.Capabilities = append(mft.Capabilities, "storage:read", "storage:write", "schedule:write")
	mft.Reports = []string{"echo"}
	m, db, actor, _ := secretFixture(t, mft)

	values, err := m.Configurations(ctx, actor, "fixture")
	if err != nil || len(values) != 1 || values[0].ConfigurationName != "Default" {
		t.Fatal(values, err)
	}
	created, err := m.CreateConfiguration(ctx, actor, "fixture", "  Lab  ")
	if err != nil || created.ConfigurationName != "Lab" || created.Manifest.ID != "fixture" || created.SHA256 != m.entries[0].SHA256 || !created.Enabled {
		t.Fatal(created, err)
	}
	id := created.ConfigurationID
	if !strings.HasPrefix(id, "config-") || m.find(id).compiled != m.entries[0].compiled {
		t.Fatal("configuration replaced approved code")
	}
	for _, pair := range [][2]string{{"fixture", "default-private"}, {id, "lab-private"}} {
		value := pair[1]
		if _, err := m.SaveSecrets(ctx, actor, pair[0], 0, []SecretChange{{Name: "token", Value: &value}}); err != nil {
			t.Fatal(err)
		}
		ciphertext, err := db.PluginSecret(ctx, actor, pair[0], "token")
		if err != nil {
			t.Fatal(err)
		}
		plain, err := m.config.Vault.Open(secretPurpose(pair[0], "token"), ciphertext)
		if err != nil || string(plain) != value {
			t.Fatal("wrong secret namespace", err)
		}
		other := "fixture"
		if pair[0] == other {
			other = id
		}
		if _, err := m.config.Vault.Open(secretPurpose(other, "token"), ciphertext); err == nil {
			t.Fatal("secret crossed configurations")
		}
		call := &invocation{entry: m.find(pair[0]), actor: actor}
		input, _ := json.Marshal(map[string]string{"name": "token"})
		secret, err := m.readSecret(ctx, call, input)
		if err != nil || string(secret) != value {
			t.Fatal(err)
		}
	}
	result, err := m.Invoke(ctx, actor, id, "echo", json.RawMessage(`{"server":"lab"}`))
	if err != nil || string(result.Data["input"]) != `{"server":"lab"}` {
		t.Fatal(result, err)
	}
	if report, err := m.ActionStatus(ctx, actor, id, "echo"); err != nil || report.State != "succeeded" {
		t.Fatal(report, err)
	}
	if report, err := m.ActionStatus(ctx, actor, "fixture", "echo"); err != nil || report.State != "never" {
		t.Fatal("report crossed servers", report, err)
	}
	call := &invocation{entry: m.find(id), actor: actor}
	if _, err := m.scheduleCall(ctx, call, "schedule.set", json.RawMessage(`{"action":"echo","interval_minutes":1,"enabled":true}`)); err != nil {
		t.Fatal(err)
	}
	schedule, err := db.PluginSchedule(ctx, actor, id)
	if err != nil {
		t.Fatal(err)
	}
	m.runSchedules(time.Unix(schedule.NextRun, 0))
	if schedule, err := db.PluginSchedule(ctx, actor, id); err != nil || schedule.NextRun <= time.Now().Unix() {
		t.Fatal(schedule, err)
	}
	list, err := m.List(ctx, actor)
	if err != nil || len(list) != 1 {
		t.Fatal("configurations leaked into package catalog", list, err)
	}
	values, err = m.Configurations(ctx, actor, "fixture")
	if err != nil || len(values) != 2 {
		t.Fatal(values, err)
	}
	values[1].Manifest.Secrets[0] = "mutated"
	if m.find(id).Manifest.Secrets[0] == "mutated" {
		t.Fatal("caller mutated runtime grants")
	}
	if _, err := m.CreateConfiguration(ctx, actor, id, "nested"); err == nil {
		t.Fatal("nested configuration")
	}
	if err := m.DeleteConfiguration(ctx, actor, "fixture", "fixture"); err == nil {
		t.Fatal("default removed")
	}
	m.find(id).active = 1
	if err := m.DeleteConfiguration(ctx, actor, "fixture", id); err == nil {
		t.Fatal("active configuration removed")
	}
	m.find(id).active = 0
	config := m.config
	m.Close()
	restarted, err := New(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if restarted.find(id) == nil || restarted.find(id).compiled != restarted.find("fixture").compiled || restarted.find(id).storage == nil {
		t.Fatal("configuration not restored")
	}
	if err := restarted.DeleteConfiguration(ctx, actor, "fixture", id); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Invoke(ctx, actor, id, "echo", json.RawMessage(`{}`)); err == nil {
		t.Fatal("removed configuration executed")
	}
	if metadata, err := restarted.SecretMetadata(ctx, actor, "fixture"); err != nil || metadata.Version != 1 {
		t.Fatal("default changed", metadata, err)
	}
}

func TestConfigurationValidationAndUnavailableStorage(t *testing.T) {
	ctx := context.Background()
	mft := manifest()
	mft.Configurations = true
	m, db, actor, _ := secretFixture(t, mft)
	for _, name := range []string{" ", strings.Repeat("a", 101), "bad\x00name", string([]byte{255})} {
		if _, err := m.CreateConfiguration(ctx, actor, "fixture", name); err == nil {
			t.Fatal("invalid name accepted")
		}
	}
	for _, id := range []string{"missing", "fixture"} {
		if id == "fixture" {
			m.entries[0].Manifest.Configurations = false
		}
		if _, err := m.Configurations(ctx, actor, id); err == nil {
			t.Fatal("unavailable configurations exposed")
		}
		if _, err := m.CreateConfiguration(ctx, actor, id, "Name"); err == nil {
			t.Fatal("unavailable creation")
		}
		if err := m.DeleteConfiguration(ctx, actor, id, "missing"); err == nil {
			t.Fatal("unavailable deletion")
		}
	}
	m.entries[0].Manifest.Configurations = true
	if err := m.DeleteConfiguration(ctx, actor, "fixture", "missing"); err == nil {
		t.Fatal("missing removed")
	}
	original := m.config.Authorize
	m.config.Authorize = func(context.Context, store.Actor, string) error { return store.ErrForbidden }
	if _, err := m.Configurations(ctx, actor, "fixture"); !errors.Is(err, store.ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := m.CreateConfiguration(ctx, actor, "fixture", "Name"); !errors.Is(err, store.ErrForbidden) {
		t.Fatal(err)
	}
	if err := m.DeleteConfiguration(ctx, actor, "fixture", "missing"); !errors.Is(err, store.ErrForbidden) {
		t.Fatal(err)
	}
	m.config.Authorize = original
	m.entries[0].Manifest.Capabilities = []string{"storage:read"}
	m.config.DataDirectory = filepath.Join(t.TempDir(), "not-directory")
	if err := os.WriteFile(m.config.DataDirectory, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateConfiguration(ctx, actor, "fixture", "Name"); err == nil {
		t.Fatal("storage failure accepted")
	}
	m.entries[0].Manifest.Capabilities = nil
	if err := db.DeleteSession(ctx, actor.SessionHash); err != nil {
		t.Fatal(err)
	}
	m.config.Authorize = func(context.Context, store.Actor, string) error { return nil }
	if _, err := m.CreateConfiguration(ctx, actor, "fixture", "Revoked"); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal(err)
	}
	if len(m.entries) != 1 {
		t.Fatal("failed persistence left runnable entry")
	}
}

func TestConfigurationStartupInheritanceLimitsAndFailures(t *testing.T) {
	ctx := context.Background()
	mft := connectionManifest()
	mft.Configurations = true
	m, db, actor, _ := secretFixture(t, mft)
	// Unknown packages and configurations belonging to non-opted-in packages stay
	// dormant; metadata cannot approve or nest a package.
	for _, value := range []store.PluginConfiguration{
		{ID: "config-missing", PluginID: "absent", Name: "Dormant"},
		{ID: "config-nested", PluginID: "config-parent", Name: "Nested"},
		{ID: "config-parent", PluginID: "fixture", Name: "Parent"},
	} {
		if err := db.CreatePluginConfiguration(ctx, actor, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.loadConfigurations(ctx); err != nil {
		t.Fatal(err)
	}
	if m.find("config-parent") == nil || m.find("config-missing") != nil || m.find("config-nested") != nil {
		t.Fatal("configuration escaped package boundary")
	}
	// Re-loading an already present runtime identity fails closed.
	if err := m.loadConfigurations(ctx); err == nil {
		t.Fatal("duplicate runtime identity accepted")
	}
	m.entries = m.entries[:1]
	m.entries[0].Manifest.Configurations = false
	if err := m.loadConfigurations(ctx); err != nil {
		t.Fatal("dormant metadata failed startup", err)
	}
	m.entries[0].Manifest.Configurations = true
	for i := 0; i < 31; i++ {
		m.entries = append(m.entries, &entry{Package: &Package{Manifest: mft, ConfigurationID: fmt.Sprint("config-bound-", i)}})
	}
	if _, err := m.CreateConfiguration(ctx, actor, "fixture", "Overflow"); err == nil {
		t.Fatal("runtime configuration cap ignored")
	}
	m.entries = m.entries[:1]
	prior := rand.Reader
	rand.Reader = bytes.NewReader(make([]byte, 16))
	m.entries = append(m.entries, &entry{Package: &Package{Manifest: mft, ConfigurationID: "config-00000000000000000000000000000000"}})
	_, err := m.CreateConfiguration(ctx, actor, "fixture", "Collision")
	rand.Reader = prior
	if err == nil {
		t.Fatal("runtime identity collision accepted")
	}
	m.entries = m.entries[:1]
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.loadConfigurations(ctx); err == nil {
		t.Fatal("configuration read failure accepted")
	}
}

func TestConfigurationStartupRejectsCorruptPathsAndStorage(t *testing.T) {
	for _, scenario := range []string{"path", "name", "storage"} {
		t.Run(scenario, func(t *testing.T) {
			mft := manifest()
			mft.Configurations = true
			m, db, actor, _ := secretFixture(t, mft)
			value := store.PluginConfiguration{ID: "config-fixture", PluginID: "fixture", Name: "Lab"}
			if scenario == "path" {
				value.ID = "../escape"
			}
			if scenario == "name" {
				value.Name = "bad\nname"
			}
			if err := db.CreatePluginConfiguration(context.Background(), actor, value); err != nil {
				t.Fatal(err)
			}
			if scenario == "storage" {
				m.entries[0].Manifest.Capabilities = []string{"storage:read"}
				root := filepath.Join(m.config.DataDirectory, value.ID)
				if err := os.MkdirAll(root, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "unexpected"), []byte("fixture"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.loadConfigurations(context.Background()); err == nil {
				t.Fatal("corrupt configuration accepted")
			}
		})
	}
}

func TestConfigurationPersistenceRechecksAuthorityAndCleansFailedCreation(t *testing.T) {
	ctx := context.Background()
	mft := connectionManifest()
	mft.Configurations = true
	m, db, actor, _ := secretFixture(t, mft)
	m.entries[0].Manifest.Capabilities = append(m.entries[0].Manifest.Capabilities, "storage:read")
	created, err := m.CreateConfiguration(ctx, actor, "fixture", "Existing")
	if err != nil {
		t.Fatal(err)
	}
	// Another package may be installed alongside a configured package.
	m.entries = append(m.entries, &entry{Package: &Package{Manifest: Manifest{ID: "other"}}})
	if values, err := m.Configurations(ctx, actor, "fixture"); err != nil || len(values) != 2 {
		t.Fatal(values, err)
	}
	if err := db.DeleteSession(ctx, actor.SessionHash); err != nil {
		t.Fatal(err)
	}
	m.config.Authorize = func(context.Context, store.Actor, string) error { return nil }
	if err := m.DeleteConfiguration(ctx, actor, "fixture", created.ConfigurationID); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal(err)
	}
	if _, err := m.CreateConfiguration(ctx, actor, "fixture", "Revoked"); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal(err)
	}
	dirs, err := os.ReadDir(m.config.DataDirectory)
	if err != nil || len(dirs) != 1 || dirs[0].Name() != created.ConfigurationID {
		t.Fatal("failed creation left private state", dirs, err)
	}
}

func TestConfigurationQuarantineDoesNotDisableApprovedPackage(t *testing.T) {
	ctx := context.Background()
	mft := manifest()
	mft.Configurations = true
	m, _, actor, _ := secretFixture(t, mft)
	branch, err := m.CreateConfiguration(ctx, actor, "fixture", "Branch")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := m.Invoke(ctx, actor, "fixture", "error", json.RawMessage(`{}`)); err == nil {
			t.Fatal("trap accepted")
		}
	}
	if m.find("fixture").Enabled {
		t.Fatal("failed configuration not quarantined")
	}
	list, err := m.List(ctx, actor)
	if err != nil || len(list) != 1 || !list[0].Enabled || list[0].State != "enabled" {
		t.Fatal("quarantined default hid approved package", list, err)
	}
	if values, err := m.Configurations(ctx, actor, "fixture"); err != nil || len(values) != 2 || values[0].Enabled || !values[1].Enabled {
		t.Fatal(values, err)
	}
	fresh, err := m.CreateConfiguration(ctx, actor, "fixture", "Fresh")
	if err != nil || !fresh.Enabled {
		t.Fatal("default quarantine spread", fresh, err)
	}
	for _, id := range []string{branch.ConfigurationID, fresh.ConfigurationID} {
		if _, err := m.Invoke(ctx, actor, id, "echo", json.RawMessage(`{}`)); err != nil {
			t.Fatal("healthy configuration disabled", err)
		}
	}
}

type configurationSaveGate struct {
	original io.Reader
	reached  chan struct{}
	release  chan struct{}
	once     sync.Once
}

func (r *configurationSaveGate) Read(data []byte) (int, error) {
	r.once.Do(func() { close(r.reached); <-r.release })
	return r.original.Read(data)
}

func TestConfigurationRemovalOrdersConnectionWrites(t *testing.T) {
	ctx := context.Background()
	mft := connectionManifest()
	mft.Configurations = true
	m, db, actor, _ := secretFixture(t, mft)
	configuration, err := m.CreateConfiguration(ctx, actor, "fixture", "Concurrent")
	if err != nil {
		t.Fatal(err)
	}
	gate := &configurationSaveGate{original: rand.Reader, reached: make(chan struct{}), release: make(chan struct{})}
	rand.Reader = gate
	defer func() { rand.Reader = gate.original }()
	saved, deleted := make(chan error, 1), make(chan error, 1)
	value := "private-connection-value"
	go func() {
		_, err := m.SaveSecrets(ctx, actor, configuration.ConfigurationID, 0, []SecretChange{{Name: "token", Value: &value}})
		saved <- err
	}()
	<-gate.reached
	started := make(chan struct{})
	originalAuthorize := m.config.Authorize
	m.config.Authorize = func(ctx context.Context, actor store.Actor, scope string) error {
		close(started)
		return originalAuthorize(ctx, actor, scope)
	}
	go func() { deleted <- m.DeleteConfiguration(ctx, actor, "fixture", configuration.ConfigurationID) }()
	<-started
	// Under the faulty ordering, removal finishes while encryption is paused.
	// Under the correction, it waits for the admitted connection save to complete.
	var removedEarly bool
	select {
	case err := <-deleted:
		if err != nil {
			t.Error(err)
		}
		removedEarly = true
	case <-time.After(100 * time.Millisecond):
	}
	close(gate.release)
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	if !removedEarly {
		if err := <-deleted; err != nil {
			t.Fatal(err)
		}
	}
	metadata, err := db.PluginSecretMetadata(ctx, actor, configuration.ConfigurationID)
	if err != nil || metadata.Version != 0 || len(metadata.Names) != 0 {
		t.Fatal("removed configuration retained a raced connection save", metadata, err)
	}
}

func TestConfigurationInventoryBrokerKeepsOwnershipSeparateAtSameOrigin(t *testing.T) {
	ctx := context.Background()
	mft := manifest()
	mft.Configurations = true
	mft.Capabilities = []string{"hosts:read", "hosts:write"}
	m, db, actor, vault := secretFixture(t, mft)
	branch, err := m.CreateConfiguration(ctx, actor, "fixture", "Restricted inventory")
	if err != nil {
		t.Fatal(err)
	}
	credential := "0123456789abcdef0123456789abcdef"
	if _, err := db.CreateCredential(ctx, actor, store.Credential{ID: credential, Name: "Key", Algorithm: "ssh-ed25519", PublicKey: "public", Fingerprint: "fingerprint"}, vault.Seal("credential:"+credential+":secret", []byte("fixture"))); err != nil {
		t.Fatal(err)
	}
	source := strings.Repeat("a", 64)
	// Tokens on the same origin can expose disjoint inventories. Neither may
	// interpret a guest outside its configuration as a remotely deleted guest.
	for i, id := range []string{"fixture", branch.ConfigurationID} {
		remote := []string{"qemu/100", "lxc/101"}[i]
		name := []string{"home", "branch"}[i]
		input, _ := json.Marshal(map[string]any{"source": source, "hosts": []pluginapi.ImportedHost{{RemoteID: remote, Host: pluginapi.Host{Name: name, Address: name + ".test", Username: "root", Port: 22, CredentialID: credential, Tags: []string{}}}}, "present": []string{remote}, "create_only": true})
		result, err := m.reconcileHosts(ctx, &invocation{entry: m.find(id), actor: actor}, input)
		if err != nil || result != (store.PluginHostResult{Created: 1}) {
			t.Fatal("configuration reconciled another inventory", result, err)
		}
	}
	input, _ := json.Marshal(map[string]any{"source": source, "hosts": []pluginapi.ImportedHost{}, "present": []string{}, "create_only": true})
	result, err := m.reconcileHosts(ctx, &invocation{entry: m.find(branch.ConfigurationID), actor: actor}, input)
	if err != nil || result != (store.PluginHostResult{Deleted: 1}) {
		t.Fatal(result, err)
	}
	hosts, err := db.Hosts(ctx, actor)
	if err != nil || len(hosts) != 1 || hosts[0].Name != "home" {
		t.Fatal("cross-configuration deletion", hosts, err)
	}
}

func TestMissingConfigurationCannotRecreateConnectionSecrets(t *testing.T) {
	m, _, actor, _ := secretFixture(t, connectionManifest())
	if _, err := m.SaveSecrets(context.Background(), actor, "missing", 0, nil); err == nil {
		t.Fatal("unknown configuration accepted secret changes")
	}
}

func TestSharedSyncOptionsUseOneScheduleAndKeepReportsIndependent(t *testing.T) {
	ctx := context.Background()
	mft := connectionManifest()
	mft.Configurations = true
	mft.ConfigurationSync = "echo"
	mft.Reports = []string{"echo"}
	mft.Capabilities = append(mft.Capabilities, "schedule:write", "notifications:send")
	m, db, actor, _ := secretFixture(t, mft)
	branch, err := m.CreateConfiguration(ctx, actor, "fixture", "Branch")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"fixture", branch.ConfigurationID} {
		address, token := "https://fixture.test", "token"
		if _, err := m.SaveSecrets(ctx, actor, id, 0, []SecretChange{{Name: "address", Value: &address}, {Name: "token", Value: &token}}); err != nil {
			t.Fatal(err)
		}
	}
	call := &invocation{entry: m.find(branch.ConfigurationID), actor: actor}
	if _, err := m.scheduleCall(ctx, call, "schedule.set", json.RawMessage(`{"action":"echo","enabled":true,"interval_minutes":30}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.scheduleCall(ctx, call, "schedule.set", json.RawMessage(`{"action":"error","enabled":true,"interval_minutes":30,"version":1}`)); err == nil {
		t.Fatal("another action replaced shared sync")
	}
	shared, err := db.PluginSchedule(ctx, actor, "fixture")
	if err != nil || shared.IntervalMinutes != 30 || !shared.Enabled {
		t.Fatal(shared, err)
	}
	if local, err := db.PluginSchedule(ctx, actor, branch.ConfigurationID); err != nil || local.Version != 0 {
		t.Fatal("configuration has its own schedule", local, err)
	}
	if _, err := m.reportCall(ctx, call, "actions.configure", json.RawMessage(`{"action":"echo"}`)); err != nil {
		t.Fatal(err)
	}
	m.runSchedules(time.Unix(shared.NextRun, 0))
	for _, id := range []string{"fixture", branch.ConfigurationID} {
		report, err := m.ActionStatus(ctx, actor, id, "echo")
		if err != nil || report.State != "succeeded" || report.Version != 1 {
			t.Fatal("shared schedule did not sync each server", report, err)
		}
	}
	values, err := m.Configurations(ctx, actor, "fixture")
	if err != nil || !values[0].ConnectionConfigured || !values[1].ConnectionConfigured {
		t.Fatal(values, err)
	}
	if err := m.DeleteConfiguration(ctx, actor, "fixture", branch.ConfigurationID); err != nil {
		t.Fatal(err)
	}
	if options, err := db.PluginSchedule(ctx, actor, "fixture"); err != nil || options.Version != shared.Version || !options.Enabled {
		t.Fatal("removal changed shared sync options", options, err)
	}
	if _, err := db.BeginPluginReport(ctx, actor, "fixture", "fixture", m.find("fixture").SHA256, "echo", m.runtimeID, "sentinel"); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishPluginReport(ctx, "fixture", "echo", "sentinel", "failed", "disabled"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 1, []SecretChange{{Name: "token", Remove: true}}); err != nil {
		t.Fatal(err)
	}
	m.runSchedules(time.Unix(shared.NextRun+1800, 0))
	if report, err := m.ActionStatus(ctx, actor, "fixture", "echo"); err != nil || report.State != "failed" {
		t.Fatal("unconfigured server was invoked", report, err)
	}
}

func TestSharedSyncManifestAndReadinessBoundaries(t *testing.T) {
	for _, change := range []func(*Manifest){
		func(m *Manifest) { m.Configurations = false },
		func(m *Manifest) { m.ConfigurationSync = "missing" },
		func(m *Manifest) { m.Reports = nil },
		func(m *Manifest) { m.Capabilities = []string{"http:request", "secrets:read"} },
		func(m *Manifest) { m.Connections = nil },
	} {
		mft := connectionManifest()
		mft.Configurations = true
		mft.ConfigurationSync = "echo"
		mft.Reports = []string{"echo"}
		mft.Capabilities = append(mft.Capabilities, "schedule:write")
		change(&mft)
		if mft.validate() == nil {
			t.Fatal("invalid shared sync declaration accepted")
		}
	}
	mft := connectionManifest()
	mft.Configurations = true
	mft.ConfigurationSync = "echo"
	mft.Reports = []string{"echo"}
	mft.Capabilities = append(mft.Capabilities, "schedule:write")
	m, db, actor, _ := secretFixture(t, mft)
	if err := db.DeleteSession(context.Background(), actor.SessionHash); err != nil {
		t.Fatal(err)
	}
	m.config.Authorize = func(context.Context, store.Actor, string) error { return nil }
	if _, err := m.Configurations(context.Background(), actor, "fixture"); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("metadata used stale read authority", err)
	}
	// A revoked delegated connection read must not start a guest invocation.
	m.runScheduledConfiguration(actor, *m.entries[0].Package, true)
	if report, err := db.PluginReport(context.Background(), actor, "fixture", "fixture", "echo"); !errors.Is(err, store.ErrUnauthorized) || report.State != "" {
		t.Fatal(report, err)
	}
}

func TestConfigurationWorkersBoundFanoutAndFinishEveryServer(t *testing.T) {
	entered := make(chan struct{}, 9)
	release := make(chan struct{})
	done := make(chan struct{})
	var active, maximum, finished atomic.Int64
	go func() {
		runWorkers(9, 4, func(int) {
			current := active.Add(1)
			for {
				previous := maximum.Load()
				if current <= previous || maximum.CompareAndSwap(previous, current) {
					break
				}
			}
			entered <- struct{}{}
			<-release
			active.Add(-1)
			finished.Add(1)
		})
		close(done)
	}()
	for range 4 {
		<-entered
	}
	select {
	case <-entered:
		t.Error("more than four concurrent server workers")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	<-done
	if maximum.Load() != 4 || finished.Load() != 9 {
		t.Fatal("server fan-out limit or completion changed", maximum.Load(), finished.Load())
	}
	runWorkers(0, 4, func(int) { t.Fatal("empty group executed") })
}

func TestSharedSyncDefaultRemovalPersistsAndRetainsPackage(t *testing.T) {
	ctx := context.Background()
	mft := connectionManifest()
	mft.Configurations, mft.ConfigurationSync = true, "echo"
	mft.Reports = []string{"echo"}
	mft.Views[0].Components = append(mft.Views[0].Components, Component{ID: "custom", Type: "custom", Label: "Custom", Document: "ui/main-custom.html", Height: 300})
	mft.Capabilities = append(mft.Capabilities, "schedule:write", "storage:read", "storage:write")
	m, db, actor, _ := secretFixture(t, mft)
	base := m.find("fixture")
	if document, err := m.Document(ctx, actor, "fixture", "main", "custom"); err != nil || len(document) == 0 {
		t.Fatal("fixture document unavailable", err)
	}
	address, token := "https://fixture.test", "private-token"
	if _, err := m.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "address", Value: &address}, {Name: "token", Value: &token}}); err != nil {
		t.Fatal(err)
	}
	call := &invocation{entry: base, actor: actor}
	if _, err := m.scheduleCall(ctx, call, "schedule.set", json.RawMessage(`{"action":"echo","enabled":true,"interval_minutes":15}`)); err != nil {
		t.Fatal(err)
	}
	schedule, err := db.PluginSchedule(ctx, actor, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	base.active = 1
	if err := m.DeleteConfiguration(ctx, actor, "fixture", "fixture"); err == nil {
		t.Fatal("active default removed")
	}
	base.active = 0
	if err := m.DeleteConfiguration(ctx, actor, "fixture", "fixture"); err != nil {
		t.Fatal(err)
	}
	if base.storage != nil {
		t.Fatal("removed default left storage open")
	}
	if _, err := os.Stat(filepath.Join(m.config.DataDirectory, "fixture")); err != nil {
		t.Fatal("private files removed", err)
	}
	if err := m.DeleteConfiguration(ctx, actor, "fixture", "fixture"); err == nil {
		t.Fatal("removed twice")
	}
	assertRemoved := func(manager *Manager) {
		t.Helper()
		if values, err := manager.Configurations(ctx, actor, "fixture"); err != nil || len(values) != 0 {
			t.Fatal("removed default reappeared", values, err)
		}
		if _, err := manager.SaveSecrets(ctx, actor, "fixture", 0, []SecretChange{{Name: "token", Value: &token}}); err == nil {
			t.Fatal("removed default accepted secret save")
		}
		if _, err := manager.SecretMetadata(ctx, actor, "fixture"); err == nil {
			t.Fatal("removed default exposed secret route")
		}
		if _, err := manager.Invoke(ctx, actor, "fixture", "echo", json.RawMessage(`{}`)); err == nil {
			t.Fatal("removed default executed")
		}
		if _, err := manager.ActionStatus(ctx, actor, "fixture", "echo"); err == nil {
			t.Fatal("removed default exposed report")
		}
		if _, err := manager.Document(ctx, actor, "fixture", "main", "custom"); err == nil {
			t.Fatal("removed default exposed document")
		}
		if list, err := manager.List(ctx, actor); err != nil || len(list) != 1 || !list[0].Enabled {
			t.Fatal("approved package disappeared", list, err)
		}
	}
	assertRemoved(m)
	m.runSchedules(time.Unix(schedule.NextRun, 0))
	if report, err := db.PluginReport(ctx, actor, "fixture", "fixture", "echo"); err != nil || report.State != "never" {
		t.Fatal("scheduler invoked removed default", report, err)
	}
	config := m.config
	m.Close()
	restarted, err := New(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	assertRemoved(restarted)
	branch, err := restarted.CreateConfiguration(ctx, actor, "fixture", "Replacement")
	if err != nil {
		t.Fatal("could not add server without Default", err)
	}
	if _, err := restarted.SaveSecrets(ctx, actor, branch.ConfigurationID, 0, []SecretChange{{Name: "address", Value: &address}, {Name: "token", Value: &token}}); err != nil {
		t.Fatal(err)
	}
	options, err := db.PluginSchedule(ctx, actor, "fixture")
	if err != nil || !options.Enabled {
		t.Fatal("shared schedule lost", options, err)
	}
	restarted.runSchedules(time.Unix(options.NextRun, 0))
	if report, err := restarted.ActionStatus(ctx, actor, branch.ConfigurationID, "echo"); err != nil || report.State != "succeeded" {
		t.Fatal("removed dispatcher did not sync replacement", report, err)
	}
	if err := restarted.DeleteConfiguration(ctx, actor, "fixture", branch.ConfigurationID); err != nil {
		t.Fatal(err)
	}
	// With Default removed, all 32 slots can hold new servers.
	for i := 0; i < 32; i++ {
		if _, err := restarted.CreateConfiguration(ctx, actor, "fixture", fmt.Sprint("Server ", i)); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := restarted.CreateConfiguration(ctx, actor, "fixture", "Overflow"); err == nil {
		t.Fatal("runtime server limit ignored after default removal")
	}
}

func TestConfigurationRemovalWaitsForEveryStatelessInvocation(t *testing.T) {
	ctx := context.Background()
	mft := manifest()
	mft.Configurations = true
	mft.Capabilities = []string{"hosts:read"}
	m, _, actor, _ := secretFixture(t, mft)
	configuration, err := m.CreateConfiguration(ctx, actor, "fixture", "Parallel")
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	m.config.Dispatch = func(ctx context.Context, _ store.Actor, method string, input json.RawMessage) (any, error) {
		if method != "hosts.list" || string(input) != "{}" {
			t.Error("unexpected SDK operation", method, string(input))
		}
		close(entered)
		select {
		case <-release:
			return []store.Host{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := m.Invoke(ctx, actor, configuration.ConfigurationID, "hosts", json.RawMessage(`{}`))
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("guest did not reach its read operation")
	}
	// Stateless calls remain concurrent; a short call must not hide the active one.
	if _, err := m.Invoke(ctx, actor, configuration.ConfigurationID, "echo", json.RawMessage(`{}`)); err != nil {
		t.Fatal("parallel stateless call refused", err)
	}
	if err := m.DeleteConfiguration(ctx, actor, "fixture", configuration.ConfigurationID); err == nil {
		t.Error("configuration removed while another invocation was still active")
	}
	finish()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if values, err := m.Configurations(ctx, actor, "fixture"); err != nil || len(values) != 2 {
		t.Fatal("busy removal changed configuration metadata", values, err)
	}
	if err := m.DeleteConfiguration(ctx, actor, "fixture", configuration.ConfigurationID); err != nil {
		t.Fatal("completed configuration could not be removed", err)
	}
}

func TestCreatedConfigurationMetadataCannotChangeApprovedManifest(t *testing.T) {
	mft := connectionManifest()
	mft.Configurations = true
	m, _, actor, _ := secretFixture(t, mft)
	configuration, err := m.CreateConfiguration(context.Background(), actor, "fixture", "Detached")
	if err != nil {
		t.Fatal(err)
	}
	configuration.Manifest.Actions[0] = "injected-action"
	configuration.Manifest.Secrets[0] = "injected-secret"
	configuration.Manifest.Connections[0].Paths[0] = "/outside-approved-path"
	runtime := m.find(configuration.ConfigurationID)
	if runtime.Manifest.Actions[0] != "echo" || runtime.Manifest.Secrets[0] != "address" || runtime.Manifest.Connections[0].Paths[0] != "/inventory" {
		t.Fatal("returned metadata mutated the approved runtime manifest")
	}
}
