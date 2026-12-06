package httpserver

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"strings"

	"piped/internal/hosts"
	"piped/internal/httpserver/response"
	"piped/internal/plugins"
	"piped/internal/problem"
	"piped/internal/store"
)

func (s *Server) listPlugins(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	list, err := s.config.Plugins.List(r.Context(), actor)
	if err != nil {
		return err
	}
	response.JSON(w, 200, map[string]any{"plugins": list})
	return nil
}

func (s *Server) invokePlugin(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	var input struct {
		Input json.RawMessage `json:"input"`
	}
	if err := response.DecodeLimit(w, r, &input, plugins.MaxInput+1024); err != nil {
		return err
	}
	result, err := s.config.Plugins.Invoke(r.Context(), actor, r.PathValue("plugin"), r.PathValue("action"), input.Input)
	if err != nil {
		return err
	}
	response.JSON(w, 200, result)
	return nil
}

// Only native embedded network enforcement can load executable custom documents.
// The Sec- header is forbidden to script; legacy browsers and direct navigation
// receive no plugin code. Keep the response policy as well as the frame requirement.
func (s *Server) pluginDocument(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	requirements := r.Header.Values("Sec-Required-Connection-Allowlist")
	if r.Header.Get("Sec-Fetch-Dest") != "iframe" || len(requirements) != 1 || requirements[0] != "()" {
		return response.Fail(http.StatusForbidden, "custom views require browser-enforced network isolation")
	}
	document, err := s.config.Plugins.Document(r.Context(), actor, r.PathValue("plugin"), r.PathValue("view"), r.PathValue("component"))
	if err != nil {
		return err
	}
	w.Header().Del("X-Frame-Options")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; connect-src 'none'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'; webrtc 'block'; frame-ancestors "+s.config.Origin)
	// The native frame requirement and this matching policy prohibit all explicit
	// outbound connections, including WebRTC, resource hints and navigation.
	w.Header().Set("Connection-Allowlist", "()")
	w.Header().Set("X-DNS-Prefetch-Control", "off")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), clipboard-read=(), clipboard-write=()")
	// The bridge is supplied by Piped, never loaded from a remote package URL.
	configuration, _ := json.Marshal(map[string]string{"origin": s.config.Origin, "document": r.URL.EscapedPath()})
	prefix := "<!doctype html><html><head><meta charset=\"utf-8\"><script data-piped=\"" + html.EscapeString(string(configuration)) + "\">" + pluginBridge + "</script></head><body>"
	_, err = io.WriteString(w, prefix+string(document)+"</body></html>") // #nosec G705 -- Approved HTML runs only in a sandboxed opaque-origin frame with native network isolation.
	return err
}

// PluginHostDispatcher offers application operations without exposing the store,
// SQL, SSH connections, private credentials or the server's encryption key.
func PluginHostDispatcher(service *hosts.Service) func(context.Context, store.Actor, string, json.RawMessage) (any, error) {
	return func(ctx context.Context, actor store.Actor, method string, data json.RawMessage) (any, error) {
		if service == nil {
			return nil, store.ErrForbidden
		}
		decode := func(target any) error {
			d := json.NewDecoder(bytes.NewReader(data))
			d.DisallowUnknownFields()
			if err := d.Decode(target); err != nil {
				return err
			}
			if err := d.Decode(new(any)); err != io.EOF {
				return problem.New(problem.Invalid, "expected one plugin request")
			}
			return nil
		}
		switch method {
		case "hosts.list":
			if strings.TrimSpace(string(data)) != "{}" && strings.TrimSpace(string(data)) != "null" {
				return nil, store.ErrForbidden
			}
			return service.List(ctx, actor)
		case "hosts.save":
			var input struct {
				ID           string   `json:"id"`
				Name         string   `json:"name"`
				Address      string   `json:"address"`
				Port         int      `json:"port"`
				Username     string   `json:"username"`
				CredentialID string   `json:"credential_id"`
				RunAsSudo    bool     `json:"run_as_sudo"`
				Tags         []string `json:"tags"`
				Version      int64    `json:"version"`
			}
			if err := decode(&input); err != nil {
				return nil, err
			}
			return service.Save(ctx, actor, input.ID, hosts.Input{Name: input.Name, Address: input.Address, Port: input.Port, Username: input.Username, CredentialID: input.CredentialID, RunAsSudo: input.RunAsSudo, Tags: input.Tags, Version: input.Version})
		case "hosts.delete":
			var input struct {
				ID      string `json:"id"`
				Version int64  `json:"version"`
			}
			if err := decode(&input); err != nil {
				return nil, err
			}
			return nil, service.Delete(ctx, actor, input.ID, input.Version)
		default:
			return nil, store.ErrForbidden
		}
	}
}

// The SDK creates its own port so authority is never transferred to a navigable window.
//
//go:embed plugin-bridge.js
var pluginBridge string

func (s *Server) pluginSecrets(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	result, err := s.config.Plugins.SecretMetadata(r.Context(), actor, r.PathValue("plugin"))
	if err != nil {
		return err
	}
	response.JSON(w, http.StatusOK, result)
	return nil
}

func (s *Server) savePluginSecrets(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	var input struct {
		Version int64                  `json:"version"`
		Secrets []plugins.SecretChange `json:"secrets"`
	}
	if err := response.DecodeLimit(w, r, &input, 512*1024); err != nil {
		return err
	}
	result, err := s.config.Plugins.SaveSecrets(r.Context(), actor, r.PathValue("plugin"), input.Version, input.Secrets)
	if err != nil {
		return err
	}
	response.JSON(w, http.StatusOK, result)
	return nil
}

func (s *Server) pluginActionStatus(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	value, err := s.config.Plugins.ActionStatus(r.Context(), actor, r.PathValue("plugin"), r.PathValue("action"))
	if err != nil {
		return err
	}
	response.JSON(w, http.StatusOK, value)
	return nil
}

func (s *Server) testPluginConnection(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	var input struct {
		Version int64                  `json:"version"`
		Secrets []plugins.SecretChange `json:"secrets"`
	}
	if err := response.DecodeLimit(w, r, &input, 512*1024); err != nil {
		return err
	}
	if err := s.config.Plugins.TestConnection(r.Context(), actor, r.PathValue("plugin"), input.Version, input.Secrets); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) previewPlugin(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	var input struct {
		Input   json.RawMessage        `json:"input"`
		Version int64                  `json:"version"`
		Secrets []plugins.SecretChange `json:"secrets"`
	}
	if err := response.DecodeLimit(w, r, &input, 512*1024); err != nil {
		return err
	}
	result, err := s.config.Plugins.Preview(r.Context(), actor, r.PathValue("plugin"), r.PathValue("action"), input.Input, input.Version, input.Secrets)
	if err != nil {
		return err
	}
	response.JSON(w, http.StatusOK, result)
	return nil
}

func (s *Server) pluginConfigurations(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	values, err := s.config.Plugins.Configurations(r.Context(), actor, r.PathValue("plugin"))
	if err != nil {
		return err
	}
	response.JSON(w, 200, map[string]any{"configurations": values})
	return nil
}

func (s *Server) createPluginConfiguration(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	var input struct {
		Name string `json:"name"`
	}
	if err := response.Decode(w, r, &input); err != nil {
		return err
	}
	value, err := s.config.Plugins.CreateConfiguration(r.Context(), actor, r.PathValue("plugin"), input.Name)
	if err != nil {
		return err
	}
	response.JSON(w, 201, value)
	return nil
}

func (s *Server) deletePluginConfiguration(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	if err := s.config.Plugins.DeleteConfiguration(r.Context(), actor, r.PathValue("plugin"), r.PathValue("configuration")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
