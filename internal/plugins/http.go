package plugins

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"piped/internal/store"
	"piped/pluginapi"
)

var errHTTP = errors.New("plugin HTTPS operation denied or failed")

func safeHTTPPath(path string) bool {
	u, err := url.Parse(path)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") || strings.ContainsAny(u.Path, "%\\\r\n\x00") {
		return false
	}
	return !slices.ContainsFunc(strings.Split(u.Path, "/"), func(part string) bool { return part == "." || part == ".." })
}

func allowedHTTPPath(connection Connection, path string) bool {
	if !safeHTTPPath(path) {
		return false
	}
	parsed, _ := url.Parse(path)
	return slices.ContainsFunc(connection.Paths, func(allowed string) bool {
		return parsed.Path == allowed || strings.HasSuffix(allowed, "/") && strings.HasPrefix(parsed.Path, allowed)
	})
}

func connectionOrigin(data []byte) (string, error) {
	u, err := url.Parse(string(data))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", errHTTP
	}
	u.Path = ""
	return u.String(), nil
}

func httpClient(insecureSkipVerify bool) *http.Client {
	return &http.Client{
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:       nil,
			DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
			// #nosec G402 -- Bypass requires both an approved archive grant and an explicit per-connection setting; new connections verify certificates.
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecureSkipVerify},
			TLSHandshakeTimeout:    2 * time.Second,
			ResponseHeaderTimeout:  2 * time.Second,
			MaxResponseHeaderBytes: 16 * 1024,
			DisableKeepAlives:      true,
		},
	}
}

func (m *Manager) httpRequest(ctx context.Context, call *invocation, input json.RawMessage) (pluginapi.HTTPResponse, error) {
	var request struct {
		Connection string `json:"connection"`
		Path       string `json:"path"`
	}
	if decode(input, &request) != nil {
		return pluginapi.HTTPResponse{}, errHTTP
	}
	for _, connection := range call.entry.Manifest.Connections {
		if connection.ID != request.Connection {
			continue
		}
		if !allowedHTTPPath(connection, request.Path) {
			return pluginapi.HTTPResponse{}, errHTTP
		}

		if err := m.config.Authorize(ctx, call.actor, store.ScopePluginsSecrets); err != nil {
			return pluginapi.HTTPResponse{}, err
		}
		values := call.connectionSecrets
		verification := call.connectionTrust
		if values == nil {
			if m.config.Store == nil || m.config.Vault == nil {
				return pluginapi.HTTPResponse{}, errHTTP
			}
			var err error
			snapshot, snapshotErr := m.config.Store.PluginConnectionSnapshot(ctx, call.actor, call.entry.id(), -1)
			err = snapshotErr
			values, verification = snapshot.Secrets, snapshot.VerifyCertificates
			if err != nil {
				return pluginapi.HTTPResponse{}, err
			}
			defer clearConnectionValues(values)
		}
		read := func(name string) ([]byte, error) {
			ciphertext, found := values[name]
			if !found || !slices.Contains(call.entry.Manifest.Secrets, name) {
				return nil, store.ErrForbidden
			}
			return m.config.Vault.Open(secretPurpose(call.entry.id(), name), ciphertext)
		}
		originData, err := read(connection.OriginSecret)
		if err != nil {
			return pluginapi.HTTPResponse{}, err
		}
		defer clear(originData)
		origin, err := connectionOrigin(originData)
		if err != nil {
			return pluginapi.HTTPResponse{}, err
		}
		token, err := read(connection.AuthorizationSecret)
		if err != nil {
			return pluginapi.HTTPResponse{}, err
		}
		defer clear(token)
		authorization := connection.AuthorizationPrefix
		if connection.AuthorizationUsernameSecret != "" {
			username, err := read(connection.AuthorizationUsernameSecret)
			if err != nil {
				return pluginapi.HTTPResponse{}, err
			}
			defer clear(username)
			authorization += string(username) + connection.AuthorizationSeparator
		}
		authorization += string(token)
		if !textOK(authorization, 8336, false) {
			return pluginapi.HTTPResponse{}, errHTTP
		}
		client := m.httpClient
		verify, configured := verification[connection.ID]
		if connection.InsecureSkipVerify && configured && !verify {
			client = m.insecureHTTPClient
		}
		body, err := fetchHTTP(ctx, client, origin+request.Path, authorization)
		if err != nil {
			return pluginapi.HTTPResponse{}, err
		}

		if err := m.config.Authorize(ctx, call.actor, store.ScopePluginsInvoke); err != nil {
			return pluginapi.HTTPResponse{}, err
		}
		source := sha256.Sum256([]byte(origin))
		return pluginapi.HTTPResponse{Body: body, Source: hex.EncodeToString(source[:])}, nil
	}
	return pluginapi.HTTPResponse{}, errHTTP
}

// fetchHTTP keeps transport failures separate from connection-secret handling.
func fetchHTTP(ctx context.Context, client *http.Client, address, authorization string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errHTTP
	}
	req.Header.Set("Authorization", authorization)
	req.Header.Set("Accept", "application/json")
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		return nil, errHTTP
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errHTTP
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 128*1024+1))
	if err != nil || len(body) > 128*1024 {
		return nil, errHTTP
	}
	return body, nil
}
