package store

import (
	"context"
	"errors"
	"fmt"
	"piped/internal/access"
	"piped/tests/testidentity"
	"reflect"
	"strings"
	"testing"
	"time"
)

func integrationFixture(t *testing.T) (*Store, Actor) {
	t.Helper()
	db := openTest(t)
	user, err := db.InitAdmin(context.Background(), "plugin-admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	actor := actorFor(t, db, user, "plugin-session")
	if _, err := db.CreateCredential(context.Background(), actor, Credential{ID: "credential", Name: "Key", PublicKey: "public", Algorithm: "ssh-ed25519", Fingerprint: "fingerprint"}, []byte("encrypted")); err != nil {
		t.Fatal(err)
	}
	return db, actor
}

func imported(id, name string) PluginHost {
	return PluginHost{RemoteID: id, Host: Host{ID: strings.ReplaceAll(id, "/", ""), Name: name, Address: name + ".lab.test", Port: 22, Username: "root", CredentialID: "credential", Tags: []string{"production"}}}
}

func TestPluginInventoryOwnershipFiltersAndAtomicity(t *testing.T) {
	ctx := context.Background()
	db, actor := integrationFixture(t)
	manual, err := db.SaveHost(ctx, actor, Host{ID: "manual", Name: "Manual", Address: "manual.test", Port: 22, Username: "root", Tags: []string{}}, []byte("ciphertext"), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	result, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", []PluginHost{imported("qemu/100", "alpha"), imported("lxc/101", "beta")}, []string{"qemu/100", "lxc/101"}, false)
	if err != nil || result != (PluginHostResult{Created: 2}) {
		t.Fatal(result, err)
	}
	before, err := db.Hosts(ctx, actor)
	if err != nil || len(before) != 3 {
		t.Fatal(before, err)
	}
	alpha := before[0]
	renamed := imported("qemu/100", "renamed")
	renamed.Host.ID = "ignored-replacement-id"
	result, err = db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", []PluginHost{renamed}, []string{"qemu/100", "lxc/101"}, false)
	if err != nil || result != (PluginHostResult{Updated: 1}) {
		t.Fatal(result, err)
	}
	list, err := db.Hosts(ctx, actor)
	if err != nil || len(list) != 3 {
		t.Fatal(list, err)
	}
	var updated Host
	for _, host := range list {
		if host.Name == "renamed" {
			updated = host
		}
	}
	if updated.ID != alpha.ID || updated.Version != 2 || updated.Address != "renamed.lab.test" {
		t.Fatal("rename lost identity", updated, alpha)
	}
	// A partial conflict rolls back the earlier update and its search index.
	conflict := imported("qemu/102", "Manual")
	snapshot := list
	if _, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", []PluginHost{imported("qemu/100", "changed"), conflict}, []string{"qemu/100", "qemu/102"}, false); !errors.Is(err, ErrHostName) {
		t.Fatal("manual host adopted", err)
	}
	list, _ = db.Hosts(ctx, actor)
	if !reflect.DeepEqual(list, snapshot) {
		t.Fatal("failed import changed inventory", list)
	}
	result, err = db.ReconcilePluginHosts(ctx, actor, "other-plugin", "source", nil, nil, false)
	if err != nil || result != (PluginHostResult{}) {
		t.Fatal("cross-plugin deletion", result, err)
	}
	result, err = db.ReconcilePluginHosts(ctx, actor, "proxmox", "other-source", nil, nil, false)
	if err != nil || result != (PluginHostResult{}) {
		t.Fatal("cross-origin deletion", result, err)
	}
	result, err = db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", nil, []string{"qemu/100"}, false)
	if err != nil || result.Deleted != 1 {
		t.Fatal(result, err)
	}
	list, _ = db.Hosts(ctx, actor)
	if len(list) != 2 {
		t.Fatal(list)
	}
	if err := db.DeleteHost(ctx, actor, manual.ID, manual.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveJob(ctx, actor, Job{ID: "job", Name: "Job", Script: "true", ExecutionMode: "sequential", HostIDs: []string{updated.ID}}, nil, true); err != nil {
		t.Fatal(err)
	}
	if result, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", nil, nil, false); err != nil || result.Deleted != 1 {
		t.Fatal("imported host deletion did not cascade", result, err)
	}
	list, _ = db.Hosts(ctx, actor)
	jobs, err := db.Jobs(ctx, actor)
	if err != nil || len(list) != 0 || len(jobs) != 1 || len(jobs[0].HostIDs) != 0 || jobs[0].Version != 2 {
		t.Fatal("cascade left stale definitions", list, jobs, err)
	}
}

func TestPluginSchedulesAreDurableVersionedScopedAndPackagePinned(t *testing.T) {
	db, actor := integrationFixture(t)
	ctx := context.Background()
	value, err := db.PluginSchedule(ctx, actor, "proxmox")
	if err != nil || value.Version != 0 {
		t.Fatal(value, err)
	}
	if claimed, err := db.ClaimPluginSchedule(ctx, "proxmox", "hash", time.Now()); err != nil || claimed.Schedule().Configuration != "" {
		t.Fatal(claimed, err)
	}
	value, err = db.SavePluginSchedule(ctx, actor, "proxmox", "hash", PluginSchedule{Action: "sync", Enabled: true, IntervalMinutes: 15}, []string{ScopePluginsInvoke, ScopeHostsRead, ScopeHostsWrite})
	if err != nil || value.Version != 1 {
		t.Fatal(value, err)
	}
	if _, err := db.SavePluginSchedule(ctx, actor, "proxmox", "hash", PluginSchedule{}, nil); err == nil {
		t.Fatal("stale schedule accepted")
	}
	for _, tc := range []struct {
		hash string
		now  int64
	}{{"hash", value.NextRun - 1}, {"different", value.NextRun}} {
		claimed, err := db.ClaimPluginSchedule(ctx, "proxmox", tc.hash, time.Unix(tc.now, 0))
		if err != nil || claimed.Schedule().Configuration != "" {
			t.Fatal("wrong package/early admission", claimed, err)
		}
	}
	claimed, err := db.ClaimPluginSchedule(ctx, "proxmox", "hash", time.Unix(value.NextRun, 0))
	if err != nil || claimed.Schedule().Action != "sync" {
		t.Fatal(claimed, err)
	}
	if err := db.Authorize(ctx, claimed, ScopeHostsWrite); err != nil {
		t.Fatal("scheduled host scope denied", err)
	}
	if err := db.Authorize(ctx, claimed, ScopeUsersWrite); !errors.Is(err, ErrForbidden) {
		t.Fatal("scheduler acquired ungranted scope", err)
	}
	if _, err := db.SavePluginSchedule(ctx, claimed, "proxmox", "hash", value, nil); !errors.Is(err, ErrForbidden) {
		t.Fatal("scheduler rearmed itself", err)
	}
	if again, err := db.ClaimPluginSchedule(ctx, "proxmox", "hash", time.Unix(value.NextRun, 0)); err != nil || again.Schedule().Configuration != "" {
		t.Fatal("slot replayed", again, err)
	}
	next, err := db.PluginSchedule(ctx, actor, "proxmox")
	if err != nil || next.NextRun != value.NextRun+900 {
		t.Fatal(next, err)
	}
	if skipped, err := db.ClaimPluginSchedule(ctx, "proxmox", "hash", time.Unix(next.NextRun+60, 0)); err != nil || skipped.Schedule().Configuration != "" {
		t.Fatal("missed slot replayed", skipped, err)
	}
	value.Version = next.Version
	value.Enabled = false
	if _, err := db.SavePluginSchedule(ctx, actor, "proxmox", "hash", value, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Authorize(ctx, claimed, ScopeHostsWrite); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("disabled schedule retained authority", err)
	}
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SavePluginSchedule(ctx, actor, "proxmox", "hash", value, nil); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("revoked caller enabled schedule", err)
	}
	if _, err := db.PluginSchedule(ctx, actor, "proxmox"); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	if _, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", nil, nil, false); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
}

func TestPluginIntegrationStorageFailuresAreAtomic(t *testing.T) {
	ctx := context.Background()
	fixture := func(t *testing.T) atomicFixture {
		f := newAtomicFixture(t)
		if _, err := f.db.SavePluginSchedule(ctx, f.actor, "fixture", "hash", PluginSchedule{Action: "sync", IntervalMinutes: 1, Enabled: true}, []string{ScopePluginsInvoke, ScopeHostsRead, ScopeHostsWrite}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.ReconcilePluginHosts(ctx, f.actor, "fixture", "source", []PluginHost{imported("qemu/100", "imported")}, []string{"qemu/100"}, false); err != nil {
			t.Fatal(err)
		}
		return f
	}
	checkStorageFaultCases(t, fixture, []atomicCase{
		{"scheduled authorization", true, func(f atomicFixture) error {
			return f.db.Authorize(ctx, Actor{User: f.actor.User, Identity: access.ScheduleIdentity{Configuration: "fixture", Approval: "hash", Action: "sync", Version: 1}}, ScopeHostsWrite)
		}},
		{"invocation authorization", true, func(f atomicFixture) error {
			actor := f.actor
			actor = actor.ForPlugin()
			return f.db.Authorize(ctx, actor, ScopeHostsWrite)
		}},
		{"match hosts", true, func(f atomicFixture) error {
			_, err := f.db.MatchPluginHosts(ctx, f.actor, "fixture", "source", []PluginHost{imported("qemu/100", "renamed"), imported("lxc/102", "new")})
			return err
		}},
		{"read schedule", true, func(f atomicFixture) error { _, err := f.db.PluginSchedule(ctx, f.actor, "fixture"); return err }},
		{"create schedule", false, func(f atomicFixture) error {
			_, err := f.db.SavePluginSchedule(ctx, f.actor, "new", "hash", PluginSchedule{Action: "sync", IntervalMinutes: 1}, []string{ScopeHostsWrite})
			return err
		}},
		{"update schedule", false, func(f atomicFixture) error {
			_, err := f.db.SavePluginSchedule(ctx, f.actor, "fixture", "hash", PluginSchedule{Action: "sync", IntervalMinutes: 1, Version: 1}, []string{ScopeHostsWrite})
			return err
		}},
		{"claim schedule", false, func(f atomicFixture) error {
			_, err := f.db.ClaimPluginSchedule(ctx, "fixture", "hash", time.Now().Truncate(time.Minute).Add(time.Minute))
			return err
		}},
		{"create import", false, func(f atomicFixture) error {
			_, err := f.db.ReconcilePluginHosts(ctx, f.actor, "fixture", "source", []PluginHost{imported("lxc/101", "new-import")}, []string{"qemu/100", "lxc/101"}, false)
			return err
		}},
		{"create-only import", false, func(f atomicFixture) error {
			_, err := f.db.ReconcilePluginHosts(ctx, f.actor, "fixture", "source", []PluginHost{imported("qemu/100", "changed"), imported("lxc/101", "new-import")}, []string{"qemu/100", "lxc/101"}, true)
			return err
		}},
		{"update and delete import", false, func(f atomicFixture) error {
			_, err := f.db.ReconcilePluginHosts(ctx, f.actor, "fixture", "source", []PluginHost{imported("qemu/100", "renamed")}, []string{"qemu/100"}, false)
			return err
		}},
		{"delete import", false, func(f atomicFixture) error {
			_, err := f.db.ReconcilePluginHosts(ctx, f.actor, "fixture", "source", nil, nil, false)
			return err
		}},
	})
}

func TestPluginInventoryAndScheduleDelegationRecheckKeyScopes(t *testing.T) {
	db, actor := integrationFixture(t)
	ctx := context.Background()
	key := APIKey{ID: "scoped-key", UserID: actor.ID, Name: "Scoped plugin", Scopes: []string{ScopePluginsWrite}, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := CreateLocalAPIKey(ctx, db, testidentity.Account(t, db, actor.User), key, "scoped-plugin-hash"); err != nil {
		t.Fatal(err)
	}
	scoped, err := db.ResolveAPIKey(ctx, "scoped-plugin-hash", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SavePluginSchedule(ctx, scoped, "fixture", "hash", PluginSchedule{Action: "sync", IntervalMinutes: 1, Enabled: true}, []string{ScopeHostsWrite}); !errors.Is(err, ErrForbidden) {
		t.Fatal("caller delegated an unowned scope", err)
	}
	for _, scopes := range []string{
		ScopePluginsInvoke + "," + ScopeHostsWrite,
		ScopePluginsInvoke + "," + ScopeHostsRead,
		ScopeHostsRead + "," + ScopeHostsWrite,
	} {
		if _, err := db.db.ExecContext(ctx, `UPDATE api_keys SET scopes = ? WHERE id = ?`, scopes, key.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ReconcilePluginHosts(ctx, scoped, "fixture", "source", nil, nil, false); !errors.Is(err, ErrForbidden) {
			t.Fatal("stale or missing scope accepted", scopes, err)
		}
	}
}

func TestPluginInvocationRevocationRejectsOtherwiseAuthorizedHostWrites(t *testing.T) {
	db, actor := integrationFixture(t)
	ctx := context.Background()
	key := APIKey{ID: "invoke-key", UserID: actor.ID, Name: "Plugin", Scopes: []string{ScopePluginsInvoke, ScopeHostsWrite}, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := CreateLocalAPIKey(ctx, db, testidentity.Account(t, db, actor.User), key, "invocation-hash"); err != nil {
		t.Fatal(err)
	}
	caller, err := db.ResolveAPIKey(ctx, "invocation-hash", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	caller = caller.ForPlugin()
	host := Host{ID: "guest-host", Name: "app", Address: "app.test", Port: 22, Username: "root", CredentialID: "credential", Tags: []string{}}
	if _, err := db.SaveHost(ctx, caller, host, nil, nil, true); err != nil {
		t.Fatal("positive control", err)
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE api_keys SET scopes = ? WHERE id = ?`, ScopeHostsWrite, key.ID); err != nil {
		t.Fatal(err)
	}
	host.ID, host.Name = "forbidden-host", "forbidden"
	if _, err := db.SaveHost(ctx, caller, host, nil, nil, true); !errors.Is(err, ErrForbidden) {
		t.Fatal("revoked plugin invocation performed host write", err)
	}
	list, err := db.Hosts(ctx, actor)
	if err != nil || len(list) != 1 || list[0].Name != "app" {
		t.Fatal("revocation changed inventory", list, err)
	}
	// A normal host API key still needs only its own endpoint scope.
	caller, _ = caller.PluginCaller()
	if _, err := db.SaveHost(ctx, caller, host, nil, nil, true); err != nil {
		t.Fatal("ordinary host API scope changed", err)
	}
}

func TestManuallyEditedImportsRemainOwnedUntilRemoteDeletion(t *testing.T) {
	ctx := context.Background()
	db, actor := integrationFixture(t)
	manual, err := db.SaveHost(ctx, actor, Host{ID: "manual-unowned", Name: "Manual", Address: "manual.lab.test", Port: 22, Username: "root"}, []byte("encrypted password"), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateCredential(ctx, actor, Credential{ID: "edited-credential", Name: "Edited key", PublicKey: "public", Algorithm: "ssh-ed25519", Fingerprint: "fingerprint-edited"}, []byte("encrypted")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", []PluginHost{imported("qemu/100", "vm"), imported("lxc/101", "ct")}, []string{"qemu/100", "lxc/101"}, false); err != nil {
		t.Fatal(err)
	}
	hosts, err := db.Hosts(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range hosts {
		if host.ID == manual.ID {
			continue
		}
		host.Name = "Edited " + host.ID
		host.Address = "192.0.2.10"
		host.Port = 2222
		host.Username = "local-admin"
		host.CredentialID = "edited-credential"
		host.Tags = []string{"locally-edited"}
		host.RunAsSudo = true
		if _, err := db.SaveHost(ctx, actor, host, nil, []byte("encrypted sudo"), false); err != nil {
			t.Fatal(err)
		}
	}
	before, err := db.Hosts(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	// A guest skipped for address discovery or filters is still present remotely.
	retained, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", nil, []string{"qemu/100", "lxc/101"}, false)
	if err != nil || retained != (PluginHostResult{}) {
		t.Fatal(retained, err)
	}
	after, err := db.Hosts(ctx, actor)
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatal("skipped imports changed local edits", after, err)
	}
	// Removing both guests from the complete inventory deletes both edited IDs.
	removed, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", nil, nil, false)
	if err != nil || removed.Deleted != 2 {
		t.Fatal("edited VM/CT imports survived remote deletion", removed, err)
	}
	remaining, err := db.Hosts(ctx, actor)
	if err != nil || len(remaining) != 1 || !reflect.DeepEqual(remaining[0], manual) {
		t.Fatal("manual host changed during owned deletion", remaining, err)
	}
}

func TestInventoryUpdatesPreserveLocalSudoPolicy(t *testing.T) {
	for _, sudo := range []bool{false, true} {
		t.Run(fmt.Sprint(sudo), func(t *testing.T) {
			db, actor := integrationFixture(t)
			ctx := context.Background()
			original := imported("qemu/100", "guest")
			if _, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", []PluginHost{original}, []string{"qemu/100"}, false); err != nil {
				t.Fatal(err)
			}
			hosts, err := db.Hosts(ctx, actor)
			if err != nil || len(hosts) != 1 {
				t.Fatal(hosts, err)
			}
			local := hosts[0]
			local.RunAsSudo = sudo
			if _, err := db.SaveHost(ctx, actor, local, nil, []byte("encrypted-sudo"), false); err != nil {
				t.Fatal(err)
			}
			desired := imported("qemu/100", "renamed")
			desired.Host.RunAsSudo = !sudo
			if result, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", []PluginHost{desired}, []string{"qemu/100"}, false); err != nil || result.Updated != 1 {
				t.Fatal(result, err)
			}
			hosts, err = db.Hosts(ctx, actor)
			if err != nil || len(hosts) != 1 {
				t.Fatal(hosts, err)
			}
			if hosts[0].ID != local.ID || hosts[0].Version != 3 || hosts[0].Name != "renamed" || hosts[0].RunAsSudo != sudo || hosts[0].HasSudoPassword != sudo {
				t.Fatal("inventory changed local policy or identity", hosts)
			}
		})
	}
}

func TestCreateOnlyInventoryPreservesExistingHosts(t *testing.T) {
	db, actor := integrationFixture(t)
	ctx := context.Background()
	for _, host := range []Host{
		{ID: "manual", Name: "Manual", Address: "manual.test", Port: 2222, Username: "operator", Tags: []string{"local"}},
		{ID: "unicode", Name: "A\u00c4Z", Address: "unicode.test", Port: 22, Username: "root", Tags: []string{}},
	} {
		if _, err := db.SaveHost(ctx, actor, host, []byte("encrypted-password"), nil, true); err != nil {
			t.Fatal(err)
		}
	}
	original := []PluginHost{imported("qemu/100", "alpha"), imported("lxc/101", "beta")}
	if result, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", original, []string{"qemu/100", "lxc/101"}, true); err != nil || result.Created != 2 {
		t.Fatal(result, err)
	}
	hosts, err := db.Hosts(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range hosts {
		if host.ID != "qemu100" {
			continue
		}
		host.Name, host.Address, host.Username, host.Port = "Local alpha", "192.0.2.50", "local-user", 2200
		host.CredentialID, host.RunAsSudo, host.Tags = "", true, []string{"local-edits"}
		if _, err := db.SaveHost(ctx, actor, host, []byte("local-password"), []byte("local-sudo"), false); err != nil {
			t.Fatal(err)
		}
	}
	before, err := db.Hosts(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	desired := []PluginHost{
		imported("qemu/100", "provider-renamed-alpha"), imported("lxc/101", "provider-renamed-beta"),
		imported("qemu/102", "mAnUaL"), imported("qemu/103", "delta"), imported("qemu/104", "DELTA"),
		imported("qemu/105", "a\u00c4z"), imported("qemu/106", "a\u00e4z"),
	}
	present := []string{"qemu/100", "lxc/101", "qemu/102", "qemu/103", "qemu/104", "qemu/105", "qemu/106"}
	result, err := db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", desired, present, true)
	if err != nil || result != (PluginHostResult{Created: 2}) {
		t.Fatal(result, err)
	}
	after, err := db.Hosts(ctx, actor)
	if err != nil || len(after) != len(before)+2 {
		t.Fatal(after, err)
	}
	for _, expected := range before {
		found := false
		for _, actual := range after {
			if actual.ID == expected.ID {
				found = true
				if !reflect.DeepEqual(actual, expected) {
					t.Fatal("existing host fields, version or secrets changed", actual, expected)
				}
			}
		}
		if !found {
			t.Fatal("existing host disappeared", expected.ID)
		}
	}
	result, err = db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", desired, present, true)
	if err != nil || result != (PluginHostResult{}) {
		t.Fatal("repeated import was not a no-op", result, err)
	}
	repeated, err := db.Hosts(ctx, actor)
	if err != nil || !reflect.DeepEqual(repeated, after) {
		t.Fatal("repeat changed existing hosts", repeated, err)
	}
	if _, err := db.SaveJob(ctx, actor, Job{ID: "owned-job", Name: "Owned job", Script: "true", ExecutionMode: "sequential", HostIDs: []string{"qemu100"}}, nil, true); err != nil {
		t.Fatal(err)
	}
	result, err = db.ReconcilePluginHosts(ctx, actor, "proxmox", "source", nil, nil, true)
	if err != nil || result != (PluginHostResult{Deleted: 4}) {
		t.Fatal("owned deletion changed or manual host was adopted", result, err)
	}
	remaining, err := db.Hosts(ctx, actor)
	if err != nil || len(remaining) != 2 || remaining[0].ID != "unicode" || remaining[1].ID != "manual" {
		t.Fatal("unowned hosts changed", remaining, err)
	}
	jobs, err := db.Jobs(ctx, actor)
	if err != nil || len(jobs) != 1 || len(jobs[0].HostIDs) != 0 || jobs[0].Version != 2 {
		t.Fatal("owned deletion did not cascade", jobs, err)
	}
}

func TestHostMatchesAreReadOnlyAndOwnershipScoped(t *testing.T) {
	db, actor := integrationFixture(t)
	ctx := context.Background()
	if _, err := db.SaveHost(ctx, actor, Host{ID: "manual-match", Name: "Taken", Address: "taken.test", Port: 22, Username: "root"}, []byte("encrypted"), nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReconcilePluginHosts(ctx, actor, "fixture", "origin", []PluginHost{imported("qemu/100", "original")}, []string{"qemu/100"}, true); err != nil {
		t.Fatal(err)
	}
	hosts, err := db.Hosts(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range hosts {
		if host.ID == "qemu100" {
			host.Name = "Locally renamed"
			if _, err := db.SaveHost(ctx, actor, host, nil, nil, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	before, err := db.Hosts(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	candidates := []PluginHost{imported("qemu/100", "remote-renamed"), imported("lxc/101", "tAkEn"), imported("qemu/102", "new")}
	matches, err := db.MatchPluginHosts(ctx, actor, "fixture", "origin", candidates)
	if err != nil || !reflect.DeepEqual(matches, []bool{true, true, false}) {
		t.Fatal(matches, err)
	}
	for _, pair := range [][2]string{{"other-plugin", "origin"}, {"fixture", "other-origin"}} {
		matches, err = db.MatchPluginHosts(ctx, actor, pair[0], pair[1], candidates)
		if err != nil || !reflect.DeepEqual(matches, []bool{false, true, false}) {
			t.Fatal("ownership crossed a plugin or origin", matches, err)
		}
	}
	after, err := db.Hosts(ctx, actor)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("matching changed hosts", after, err)
	}
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MatchPluginHosts(ctx, actor, "fixture", "origin", candidates); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("revoked session matched hosts", err)
	}
}

func TestHostMatchingRechecksCurrentCallerScopes(t *testing.T) {
	db, owner := integrationFixture(t)
	ctx := context.Background()
	all := []string{ScopeHostsRead, ScopePluginsInvoke}
	key := APIKey{ID: "match-scope-key", UserID: owner.ID, Name: "Match scopes", Scopes: all, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := CreateLocalAPIKey(ctx, db, testidentity.Account(t, db, owner.User), key, "match-scope-hash"); err != nil {
		t.Fatal(err)
	}
	caller, err := db.ResolveAPIKey(ctx, "match-scope-hash", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	candidates := []PluginHost{imported("qemu/100", "new")}
	if matches, err := db.MatchPluginHosts(ctx, caller, "fixture", "origin", candidates); err != nil || !reflect.DeepEqual(matches, []bool{false}) {
		t.Fatal(matches, err)
	}
	for _, remaining := range []string{ScopeHostsRead, ScopePluginsInvoke} {
		if _, err := db.db.ExecContext(ctx, `UPDATE api_keys SET scopes = ? WHERE id = ?`, remaining, key.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.MatchPluginHosts(ctx, caller, "fixture", "origin", candidates); !errors.Is(err, ErrForbidden) {
			t.Fatal("cached scope bypassed current authority", remaining, err)
		}
	}
}
