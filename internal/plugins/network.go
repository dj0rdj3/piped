package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"piped/internal/store"
	"piped/pluginapi"
)

var networkName = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*\.?$`)
var errNetwork = errors.New("plugin network request denied or failed")

func (m *Manager) lookupHosts(ctx context.Context, call *invocation, input json.RawMessage) ([]pluginapi.DNSResult, error) {
	var request struct {
		Names []string `json:"names"`
	}
	if decode(input, &request) != nil || len(request.Names) < 1 || len(request.Names) > 1000 {
		return nil, errNetwork
	}
	seen := map[string]bool{}
	for _, name := range request.Names {
		key := strings.ToLower(name)
		if len(name) > 253 || !networkName.MatchString(name) || seen[key] {
			return nil, errNetwork
		}
		seen[key] = true
	}
	if err := m.config.Authorize(ctx, call.actor, store.ScopePluginsInvoke); err != nil {
		return nil, err
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result := make([]pluginapi.DNSResult, len(request.Names))
	runWorkers(len(result), 16, func(index int) {
		name := request.Names[index]
		query := name
		if _, err := netip.ParseAddr(query); err != nil && strings.Contains(query, ".") && !strings.HasSuffix(query, ".") {
			query += "."
		}
		addresses, err := m.lookupIP(lookupCtx, query)
		status := "unavailable"
		var dnsError *net.DNSError
		if err == nil && len(addresses) > 0 {
			status = "resolved"
		} else if err == nil || errors.As(err, &dnsError) && dnsError.IsNotFound {
			status = "missing"
		}
		result[index] = pluginapi.DNSResult{Name: name, Status: status}
	})
	if err := m.config.Authorize(ctx, call.actor, store.ScopePluginsInvoke); err != nil {
		return nil, err
	}
	return result, nil
}

func systemLookup(ctx context.Context, name string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", name)
}

func selectHTTPFields(body []byte, root, fields []string) (pluginapi.SelectedObject, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil || object == nil {
		return nil, errNetwork
	}
	for _, name := range root {
		var child map[string]json.RawMessage
		if json.Unmarshal(object[name], &child) != nil || child == nil {
			return nil, errNetwork
		}
		object = child
	}
	selected := pluginapi.SelectedObject{}
	for _, name := range fields {
		if value, ok := object[name]; ok {
			selected[name] = value
		}
	}
	return selected, nil
}

func (m *Manager) httpBatch(ctx context.Context, call *invocation, input json.RawMessage) ([]pluginapi.HTTPResponse, error) {
	var request struct {
		Connection string   `json:"connection"`
		Paths      []string `json:"paths"`
		Root       []string `json:"root"`
		Fields     []string `json:"fields"`
	}
	if decode(input, &request) != nil || len(request.Paths) < 1 || len(request.Paths) > 128 || len(request.Root) > 8 || len(request.Fields) < 1 || len(request.Fields) > 128 {
		return nil, errNetwork
	}
	for _, key := range append(append([]string(nil), request.Root...), request.Fields...) {
		if !textOK(key, 64, false) {
			return nil, errNetwork
		}
	}
	// Validate every path before making any request, including paths later in a batch.
	var connection *Connection
	for index := range call.entry.Manifest.Connections {
		if call.entry.Manifest.Connections[index].ID == request.Connection {
			connection = &call.entry.Manifest.Connections[index]
			break
		}
	}
	if connection == nil {
		return nil, errNetwork
	}
	for _, path := range request.Paths {
		if !allowedHTTPPath(*connection, path) {
			return nil, errNetwork
		}
	}
	values := call.connectionSecrets
	verification := call.connectionTrust
	if values == nil {
		if m.config.Store == nil || m.config.Vault == nil {
			return nil, errNetwork
		}
		var err error
		snapshot, snapshotErr := m.config.Store.PluginConnectionSnapshot(ctx, call.actor, call.entry.id(), -1)
		err = snapshotErr
		values, verification = snapshot.Secrets, snapshot.VerifyCertificates
		if err != nil {
			return nil, err
		}
		defer clearConnectionValues(values)
	}
	snapshot := &invocation{entry: call.entry, actor: call.actor, connectionSecrets: values, connectionTrust: verification}
	result := make([]pluginapi.HTTPResponse, len(request.Paths))
	runWorkers(len(result), 16, func(index int) {
		encoded, _ := json.Marshal(struct {
			Connection string `json:"connection"`
			Path       string `json:"path"`
		}{request.Connection, request.Paths[index]})
		response, err := m.httpRequest(ctx, snapshot, encoded)
		if err == nil {
			response.Selected, err = selectHTTPFields(response.Body, request.Root, request.Fields)
		}
		clear(response.Body)
		response.Body = nil
		if err != nil {
			response = pluginapi.HTTPResponse{Error: "request unavailable"}
		}
		result[index] = response
	})
	if err := m.config.Authorize(ctx, call.actor, store.ScopePluginsInvoke); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > MaxOutput-1024 {
		return nil, errNetwork
	}
	return result, nil
}
