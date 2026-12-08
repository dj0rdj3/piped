package access

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAuthenticationOriginsCannotCombineSessionKeyAndScheduleAuthority(t *testing.T) {
	for _, fixture := range []struct {
		identity                             Identity
		session, key, purpose, configuration string
	}{
		{nil, "", "", "", ""},
		{SessionIdentity{Hash: "session-digest"}, "session-digest", "", "", ""},
		{KeyIdentity{Hash: "key-digest", Purpose: "production"}, "", "key-digest", "production", ""},
		{KeyIdentity{Hash: "development-digest", Purpose: "development"}, "", "development-digest", "development", ""},
		{ScheduleIdentity{Configuration: "server-one", Approval: "approved-digest", Action: "sync", Version: 7}, "", "", "", "server-one"},
	} {
		actor := Authenticated(Account{User: User{ID: 9, Username: "admin"}, PasswordHash: "private-password-hash"}, fixture.identity)
		if actor.SessionHash() != fixture.session || actor.APIKeyHash() != fixture.key || actor.APIKeyPurpose() != fixture.purpose || actor.Schedule().Configuration != fixture.configuration {
			t.Fatal("authentication origins were combined", fixture)
		}
		if fixture.configuration != "" && (actor.Schedule().Approval != "approved-digest" || actor.Schedule().Action != "sync" || actor.Schedule().Version != 7) {
			t.Fatal("delegated identity lost its binding")
		}
		data, err := json.Marshal(actor)
		if err != nil {
			t.Fatal(err)
		}
		for _, private := range []string{"session-digest", "key-digest", "development-digest", "approved-digest", "private-password-hash"} {
			if strings.Contains(string(data), private) {
				t.Fatal("private authentication metadata serialized")
			}
		}
	}
}

func TestPrivateAuthenticationRecordsCannotBecomeTransportResults(t *testing.T) {
	account := Account{User: User{ID: 1, Username: "admin"}, PasswordHash: "sensitive-argon-record"}
	if _, err := json.Marshal(account); err == nil {
		t.Fatal("private account serialized")
	}
	actor := Authenticated(account, SessionIdentity{Hash: "session-reference"})
	if !actor.MatchesPasswordVersion("sensitive-argon-record") || actor.MatchesPasswordVersion("changed-argon-record") || (Actor{}).MatchesPasswordVersion("sensitive-argon-record") {
		t.Fatal("password version binding lost")
	}
	data, err := json.Marshal(actor.User)
	if err != nil || strings.Contains(string(data), "sensitive") || strings.Contains(string(data), "password") {
		t.Fatal("public caller contains credential material", err)
	}
}

func TestPluginIdentityKeepsItsOriginAndIsIdempotentlyRestricted(t *testing.T) {
	origin := Authenticated(Account{User: User{ID: 7}, PasswordHash: "verified-version"}, KeyIdentity{Hash: "personal-key-digest", Purpose: "production"})
	restricted := origin.ForPlugin().ForPlugin()
	if restricted.APIKeyHash() != "personal-key-digest" || restricted.APIKeyPurpose() != "production" || restricted.SessionHash() != "" || restricted.Schedule().Configuration != "" {
		t.Fatal("plugin invocation changed caller origin")
	}
	restored, ok := restricted.PluginCaller()
	if !ok || restored.Identity != origin.Identity || !restored.MatchesPasswordVersion("verified-version") {
		t.Fatal("plugin restriction lost credential version")
	}
	if _, ok := origin.PluginCaller(); ok {
		t.Fatal("ordinary caller became a plugin invocation")
	}
	session := Authenticated(Account{User: User{ID: 8}, PasswordHash: "session-version"}, SessionIdentity{Hash: "session-digest"}).ForPlugin()
	if session.SessionHash() != "session-digest" || session.APIKeyHash() != "" {
		t.Fatal("plugin caller acquired another origin")
	}
	scheduled := (Actor{User: User{ID: 9}, Identity: ScheduleIdentity{Configuration: "branch", Approval: "approved", Action: "sync", Version: 4}}).ForPlugin()
	if scheduled.Schedule().Configuration != "branch" || scheduled.Schedule().Version != 4 {
		t.Fatal("delegated plugin origin lost its schedule")
	}
}
