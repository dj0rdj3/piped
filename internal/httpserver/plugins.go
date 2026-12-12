package httpserver

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"html"
	"io"
	"io/fs"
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

// Only the trusted renderer runs in this document. Package HTML is a JSON string
// passed to a network-restricted, opaque-origin worker, never executable markup.
// Direct navigation cannot obtain a plugin document or a usable SDK capability.
func (s *Server) pluginDocument(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	if r.Header.Get("Sec-Fetch-Dest") != "iframe" {
		return response.Fail(http.StatusForbidden, "custom views require an isolated renderer")
	}
	document, err := s.config.Plugins.Document(r.Context(), actor, r.PathValue("plugin"), r.PathValue("view"), r.PathValue("component"))
	if err != nil {
		return err
	}
	if s.config.Assets == nil {
		return problem.New(problem.Unavailable, "plugin renderer is unavailable")
	}
	runtime, err := fs.ReadFile(s.config.Assets, "plugin-runtime.js")
	if err != nil {
		return err
	}
	nonce := rand.Text()
	w.Header().Del("X-Frame-Options")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; script-src 'nonce-"+nonce+"'; worker-src blob:; style-src 'unsafe-inline'; img-src data:; connect-src 'none'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors "+s.config.Origin)
	w.Header().Set("X-DNS-Prefetch-Control", "off")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), clipboard-read=(), clipboard-write=()")
	// The bridge is supplied by Piped, never loaded from a remote package URL.
	configuration, _ := json.Marshal(map[string]string{"origin": s.config.Origin, "document": r.URL.EscapedPath()})
	encoded, _ := json.Marshal(string(document))
	prefix := "<!doctype html><html><head><meta charset=\"utf-8\"><script nonce=\"" + nonce + "\" data-piped=\"" + html.EscapeString(string(configuration)) + "\">" + pluginBridge + "</script></head><body><script nonce=\"" + nonce + "\">"
	_, err = io.WriteString(w, prefix+string(runtime)+"</script><script nonce=\""+nonce+"\">PipedPluginView.start("+string(encoded)+").catch(()=>{document.body.textContent='The custom view could not start (plugin_view_failed).';});</script></body></html>") // #nosec G705 -- Only application-owned code is executable; encoding/json escapes package markup, and the trusted renderer validates remote DOM data.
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
		Version int64 `json:"version"`
		plugins.ConnectionChanges
	}
	if err := response.DecodeLimit(w, r, &input, 512*1024); err != nil {
		return err
	}
	result, err := s.config.Plugins.SaveConnection(r.Context(), actor, r.PathValue("plugin"), input.Version, input.ConnectionChanges)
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
		Version int64 `json:"version"`
		plugins.ConnectionChanges
	}
	if err := response.DecodeLimit(w, r, &input, 512*1024); err != nil {
		return err
	}
	if err := s.config.Plugins.TestConnectionDraft(r.Context(), actor, r.PathValue("plugin"), input.Version, input.ConnectionChanges); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) previewPlugin(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	var input struct {
		Input   json.RawMessage `json:"input"`
		Version int64           `json:"version"`
		plugins.ConnectionChanges
	}
	if err := response.DecodeLimit(w, r, &input, 512*1024); err != nil {
		return err
	}
	result, err := s.config.Plugins.PreviewConnection(r.Context(), actor, r.PathValue("plugin"), r.PathValue("action"), input.Input, input.Version, input.ConnectionChanges)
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
