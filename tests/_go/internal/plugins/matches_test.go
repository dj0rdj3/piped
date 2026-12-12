package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"piped/tests/testidentity"
	"reflect"
	"strings"
	"testing"
	"time"

	"piped/internal/store"
	"piped/pluginapi"
)

func TestHostMatchBrokerValidationAndNormalization(t *testing.T) {
	m, db, actor, _ := secretFixture(t, manifest())
	ctx := context.Background()
	call := &invocation{entry: m.entries[0], actor: actor}
	if _, err := db.SaveHost(ctx, actor, store.Host{ID: "manual", Name: "Taken", Address: "taken.test", Port: 22, Username: "root"}, []byte("encrypted"), nil, true); err != nil {
		t.Fatal(err)
	}
	source := strings.Repeat("A", 64)
	encode := func(source string, candidates []pluginapi.HostCandidate) json.RawMessage {
		data, err := json.Marshal(map[string]any{"source": source, "candidates": candidates})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	input := encode(source, []pluginapi.HostCandidate{{RemoteID: "vm/100", Name: " tAkEn "}, {RemoteID: "vm/101", Name: strings.Repeat("\u00e9", 100)}})
	matched, err := m.matchHosts(ctx, call, input)
	if err != nil || !reflect.DeepEqual(matched, []bool{true, false}) {
		t.Fatal(matched, err)
	}
	for _, bad := range []json.RawMessage{
		json.RawMessage(`{}`), json.RawMessage(`{"extra":true}`), json.RawMessage(`[]`),
		encode("not-hex", nil), encode(strings.Repeat("a", 62), nil),
		encode(source, make([]pluginapi.HostCandidate, 1001)),
		encode(source, []pluginapi.HostCandidate{{RemoteID: "", Name: "host"}}),
		encode(source, []pluginapi.HostCandidate{{RemoteID: strings.Repeat("x", 65), Name: "host"}}),
		encode(source, []pluginapi.HostCandidate{{RemoteID: "same", Name: "one"}, {RemoteID: "same", Name: "two"}}),
		encode(source, []pluginapi.HostCandidate{{RemoteID: "one", Name: " "}}),
		encode(source, []pluginapi.HostCandidate{{RemoteID: "one", Name: "bad\nname"}}),
		encode(source, []pluginapi.HostCandidate{{RemoteID: "one", Name: strings.Repeat("x", 401)}}),
		encode(source, []pluginapi.HostCandidate{{RemoteID: "one", Name: strings.Repeat("\u00e9", 101)}}),
	} {
		if _, err := m.matchHosts(ctx, call, bad); err == nil {
			t.Fatal("invalid candidates accepted", string(bad))
		}
	}
	if _, err := (&Manager{}).matchHosts(ctx, call, input); err == nil {
		t.Fatal("unavailable store accepted")
	}
	if err := db.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.matchHosts(ctx, call, input); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("revoked match accepted", err)
	}
}

func TestHostMatchingRequiresGrantAndFreshReadScopeInWASIAndPreview(t *testing.T) {
	ctx := context.Background()
	for _, grant := range []bool{false, true} {
		mft := previewManifest()
		mft.Actions = append(mft.Actions, "matches", "preview-matches")
		mft.Views[0].Components[0].PreviewAction = "preview-matches"
		if grant {
			mft.Capabilities = []string{"hosts:read"}
		}
		m, db, actor, _ := secretFixture(t, mft)
		if _, err := db.SaveHost(ctx, actor, store.Host{ID: "manual", Name: "Taken", Address: "taken.test", Port: 22, Username: "root"}, []byte("encrypted"), nil, true); err != nil {
			t.Fatal(err)
		}
		input := json.RawMessage(`{"source":"` + strings.Repeat("a", 64) + `","candidates":[{"remote_id":"vm/100","name":"taken"}]}`)
		before, err := db.Hosts(ctx, actor)
		if err != nil {
			t.Fatal(err)
		}
		for _, read := range []bool{false, true} {
			scopes := []string{store.ScopePluginsInvoke}
			if read {
				scopes = append(scopes, store.ScopeHostsRead)
			}
			id := fmt.Sprint(grant, read)
			key := store.APIKey{ID: id, Name: "Match fixture", UserID: actor.ID, Scopes: scopes, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}
			hash := "host-match-" + id
			if err := store.CreateLocalAPIKey(ctx, db, testidentity.Account(t, db, actor.User), key, hash); err != nil {
				t.Fatal(err)
			}
			caller, err := db.ResolveAPIKey(ctx, hash, time.Now().Unix())
			if err != nil {
				t.Fatal(err)
			}
			for _, preview := range []bool{false, true} {
				var result Result
				if preview {
					result, err = m.Preview(ctx, caller, "fixture", "preview-matches", input, 0, nil)
				} else {
					result, err = m.Invoke(ctx, caller, "fixture", "matches", input)
				}
				allowed := grant && read
				if err != nil || string(result.Data["denied"]) != fmt.Sprint(!allowed) {
					t.Fatal("matching bypassed grants or fresh scope", grant, read, preview, result, err)
				}
				if allowed && string(result.Data["matches"]) != "[true]" {
					t.Fatal(result)
				}
			}
		}
		after, err := db.Hosts(ctx, actor)
		if err != nil || !reflect.DeepEqual(before, after) {
			t.Fatal("read-only matching changed hosts", after, err)
		}
	}
}
