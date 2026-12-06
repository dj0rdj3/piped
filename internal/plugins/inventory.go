package plugins

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"piped/internal/hosts"
	"piped/internal/store"
	"piped/pluginapi"
)

func (m *Manager) matchHosts(ctx context.Context, call *invocation, input json.RawMessage) ([]bool, error) {
	denied := errors.New("invalid plugin host candidates")
	var request struct {
		Source     string                    `json:"source"`
		Candidates []pluginapi.HostCandidate `json:"candidates"`
	}
	if m.config.Store == nil || decode(input, &request) != nil || len(request.Candidates) > 1000 {
		return nil, denied
	}
	source, err := hex.DecodeString(request.Source)
	if err != nil || len(source) != 32 {
		return nil, denied
	}
	candidates := make([]store.PluginHost, 0, len(request.Candidates))
	seen := map[string]bool{}
	for _, candidate := range request.Candidates {
		name := strings.TrimSpace(candidate.Name)
		if !textOK(candidate.RemoteID, 64, false) || seen[candidate.RemoteID] || !textOK(name, 400, false) || utf8.RuneCountInString(name) > 100 {
			return nil, denied
		}
		seen[candidate.RemoteID] = true
		candidates = append(candidates, store.PluginHost{RemoteID: candidate.RemoteID, Host: store.Host{Name: name}})
	}
	return m.config.Store.MatchPluginHosts(ctx, call.actor, call.entry.id(), strings.ToLower(request.Source), candidates)
}

func (m *Manager) listCredentials(ctx context.Context, call *invocation, input json.RawMessage) ([]store.Credential, error) {
	if m.config.Store == nil || string(input) != "{}" {
		return nil, store.ErrForbidden
	}
	return m.config.Store.Credentials(ctx, call.actor)
}

func (m *Manager) reconcileHosts(ctx context.Context, call *invocation, input json.RawMessage) (store.PluginHostResult, error) {
	denied := errors.New("invalid plugin inventory")
	var request struct {
		Source     string                   `json:"source"`
		Hosts      []pluginapi.ImportedHost `json:"hosts"`
		Present    []string                 `json:"present"`
		CreateOnly bool                     `json:"create_only"`
	}
	if m.config.Store == nil || !slices.Contains(call.entry.Manifest.Capabilities, "hosts:read") || decode(input, &request) != nil || len(request.Hosts) > 1000 || len(request.Present) > 1000 {
		return store.PluginHostResult{}, denied
	}
	source, err := hex.DecodeString(request.Source)
	if err != nil || len(source) != 32 {
		return store.PluginHostResult{}, denied
	}
	present := map[string]bool{}
	for _, id := range request.Present {
		if !textOK(id, 64, false) || present[id] {
			return store.PluginHostResult{}, denied
		}
		present[id] = true
	}
	desired := []store.PluginHost{}
	seen := map[string]bool{}
	for _, item := range request.Hosts {
		if !present[item.RemoteID] || seen[item.RemoteID] {
			return store.PluginHostResult{}, denied
		}
		seen[item.RemoteID] = true
		host, err := hosts.Normalize(hosts.Input{Name: item.Host.Name, Address: item.Host.Address, Port: item.Host.Port, Username: item.Host.Username, CredentialID: item.Host.CredentialID, Tags: item.Host.Tags, RunAsSudo: item.Host.RunAsSudo})
		if err != nil || host.CredentialID == "" || item.Host.ID != "" || item.Host.Version != 0 {
			return store.PluginHostResult{}, denied
		}
		id := make([]byte, 16)
		_, _ = rand.Read(id)
		host.ID = hex.EncodeToString(id)
		desired = append(desired, store.PluginHost{RemoteID: item.RemoteID, Host: host})
	}
	// Scope the source to an opaque fingerprint, never an arbitrary filesystem path.
	return m.config.Store.ReconcilePluginHosts(ctx, call.actor, call.entry.id(), strings.ToLower(request.Source), desired, request.Present, request.CreateOnly)
}
