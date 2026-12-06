// Package plugins loads explicitly approved local packages and runs their backends
// in a bounded WebAssembly sandbox. It never loads native Go or browser modules.
package plugins

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxInput    = 64 * 1024
	MaxOutput   = 256 * 1024
	maxDocument = 1024 * 1024
)

var identifier = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)

type Connection struct {
	InsecureSkipVerify          bool     `json:"insecure_skip_verify,omitempty"`
	AuthorizationUsernameSecret string   `json:"authorization_username_secret,omitempty"`
	AuthorizationSeparator      string   `json:"authorization_separator,omitempty"`
	ID                          string   `json:"id"`
	OriginSecret                string   `json:"origin_secret"`
	AuthorizationSecret         string   `json:"authorization_secret"`
	AuthorizationPrefix         string   `json:"authorization_prefix,omitempty"`
	Paths                       []string `json:"paths"`
}

type ReportContext struct {
	Job        string `json:"job"`
	Connection string `json:"connection"`
}

type Manifest struct {
	ConfigurationSync  string                   `json:"configuration_sync,omitempty"`
	Configurations     bool                     `json:"configurations,omitempty"`
	ReportContext      map[string]ReportContext `json:"report_context,omitempty"`
	ConnectionTest     string                   `json:"connection_test,omitempty"`
	SecretPlaceholders map[string]string        `json:"secret_placeholders,omitempty"`
	Reports            []string                 `json:"reports,omitempty"`
	Connections        []Connection             `json:"connections,omitempty"`
	API                int                      `json:"api"`
	ID                 string                   `json:"id"`
	Name               string                   `json:"name"`
	Version            string                   `json:"version"`
	Description        string                   `json:"description,omitempty"`
	Backend            string                   `json:"backend,omitempty"`
	Capabilities       []string                 `json:"capabilities"`
	Secrets            []string                 `json:"secrets,omitempty"`
	Actions            []string                 `json:"actions"`
	Views              []View                   `json:"views"`
}

type View struct {
	Load       string      `json:"load,omitempty"`
	ID         string      `json:"id"`
	Title      string      `json:"title"`
	Components []Component `json:"components"`
}

// Components contain data only. No expressions, templates, HTML or arbitrary
// component names are ever evaluated in the application page.
type Component struct {
	PreviewAction          string   `json:"preview_action,omitempty"`
	AfterAction            string   `json:"after_action,omitempty"`
	CleanLabel             string   `json:"clean_label,omitempty"`
	SaveConnection         bool     `json:"save_connection,omitempty"`
	ConnectionPreviewLabel string   `json:"connection_preview_label,omitempty"`
	ID                     string   `json:"id"`
	Type                   string   `json:"type"`
	Label                  string   `json:"label"`
	Text                   string   `json:"text,omitempty"`
	Data                   string   `json:"data,omitempty"`
	Action                 string   `json:"action,omitempty"`
	Fields                 []Field  `json:"fields,omitempty"`
	Columns                []Column `json:"columns,omitempty"`
	Document               string   `json:"document,omitempty"`
	Height                 int      `json:"height,omitempty"`
}

type Field struct {
	Section  string `json:"section,omitempty"`
	Options  string `json:"options,omitempty"`
	ID       string `json:"id"`
	Label    string `json:"label"`
	Type     string `json:"type"`
	Required bool   `json:"required,omitempty"`
}

type Column struct {
	WarningEmphasis bool   `json:"warning_emphasis,omitempty"`
	Warning         string `json:"warning,omitempty"`
	Key             string `json:"key"`
	Label           string `json:"label"`
}

func decode(data []byte, target any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("expected one JSON value")
	}
	return nil
}

func textOK(value string, limit int, empty bool) bool {
	return utf8.ValidString(value) && len(value) <= limit && (empty || strings.TrimSpace(value) != "") && !strings.ContainsFunc(value, unicode.IsControl)
}

func (m Manifest) validate() error {
	bad := errors.New("invalid plugin manifest; see docs/PLUGINS.md")
	if m.API != 1 || !identifier.MatchString(m.ID) || !textOK(m.Name, 100, false) ||
		!textOK(m.Version, 64, false) || !textOK(m.Description, 512, true) ||
		len(m.Views) == 0 || len(m.Views) > 16 || len(m.Actions) > 32 || len(m.Capabilities) > 10 || len(m.Connections) > 4 || len(m.Secrets) > 16 {
		return bad
	}
	if m.Backend != "" && m.Backend != "backend.wasm" {
		return bad
	}
	seen := map[string]bool{}
	for _, capability := range m.Capabilities {
		if !slices.Contains([]string{"hosts:read", "hosts:write", "storage:read", "storage:write", "secrets:read", "http:request", "dns:lookup", "schedule:write", "credentials:read", "notifications:send"}, capability) || seen[capability] {
			return bad
		}
		seen[capability] = true
	}
	if len(m.Secrets) > 0 && (!seen["secrets:read"] || m.Backend == "") {
		return bad
	}
	secretNames := map[string]bool{}
	for _, name := range m.Secrets {
		if !identifier.MatchString(name) || secretNames[name] {
			return bad
		}
		secretNames[name] = true
	}
	for name, value := range m.SecretPlaceholders {
		if !secretNames[name] || !textOK(value, 256, false) {
			return bad
		}
	}
	connections := map[string]bool{}
	for _, c := range m.Connections {
		if !identifier.MatchString(c.ID) || connections[c.ID] || !seen["http:request"] || !secretNames[c.OriginSecret] || !secretNames[c.AuthorizationSecret] || !textOK(c.AuthorizationPrefix, 128, true) || len(c.Paths) == 0 || len(c.Paths) > 8 {
			return bad
		}
		if c.AuthorizationUsernameSecret != "" {
			if !secretNames[c.AuthorizationUsernameSecret] || c.AuthorizationUsernameSecret == c.OriginSecret || c.AuthorizationUsernameSecret == c.AuthorizationSecret || !textOK(c.AuthorizationSeparator, 16, false) {
				return bad
			}
		} else if c.AuthorizationSeparator != "" {
			return bad
		}
		connections[c.ID] = true
		for _, path := range c.Paths {
			if !safeHTTPPath(path) || strings.ContainsAny(path, "?%") {
				return bad
			}
		}
	}
	seen = map[string]bool{}
	for _, action := range m.Actions {
		if !identifier.MatchString(action) || seen[action] || m.Backend == "" {
			return bad
		}
		seen[action] = true
	}
	reports := map[string]bool{}
	for _, action := range m.Reports {
		if !seen[action] || reports[action] {
			return bad
		}
		reports[action] = true
	}
	if m.ConfigurationSync != "" && (!m.Configurations || !seen[m.ConfigurationSync] || !reports[m.ConfigurationSync] || !slices.Contains(m.Capabilities, "schedule:write") || len(m.Connections) == 0) {
		return bad
	}
	if m.ConnectionTest != "" && (!seen[m.ConnectionTest] || len(m.Connections) == 0 || reports[m.ConnectionTest]) {
		return bad
	}
	for action, context := range m.ReportContext {
		if !reports[action] || !textOK(context.Job, 100, false) || !connections[context.Connection] {
			return bad
		}
	}
	views := map[string]bool{}
	for _, view := range m.Views {
		if !identifier.MatchString(view.ID) || !textOK(view.Title, 100, false) || views[view.ID] || view.Load != "" && !seen[view.Load] || len(view.Components) == 0 || len(view.Components) > 32 {
			return bad
		}
		views[view.ID] = true
		components := map[string]bool{}
		for _, c := range view.Components {
			if c.Type != "form" && (c.PreviewAction != "" || c.AfterAction != "" || c.CleanLabel != "" || c.SaveConnection || c.ConnectionPreviewLabel != "") ||
				c.PreviewAction != "" && (!seen[c.PreviewAction] || c.PreviewAction == c.Action || c.PreviewAction == c.AfterAction || c.PreviewAction == m.ConnectionTest || reports[c.PreviewAction]) ||
				c.AfterAction != "" && (!seen[c.AfterAction] || c.AfterAction == c.Action || c.AfterAction == m.ConnectionTest) ||
				c.CleanLabel != "" && (c.AfterAction == "" || !textOK(c.CleanLabel, 100, false)) ||
				c.ConnectionPreviewLabel != "" && (!c.SaveConnection || c.PreviewAction == "" || m.ConnectionTest == "" || !textOK(c.ConnectionPreviewLabel, 100, false)) ||
				c.SaveConnection && len(m.Connections) == 0 {
				return bad
			}
			if !identifier.MatchString(c.ID) || components[c.ID] || !textOK(c.Label, 100, false) || !textOK(c.Text, 4096, true) ||
				c.Data != "" && !identifier.MatchString(c.Data) || c.Action != "" && !seen[c.Action] {
				return bad
			}
			components[c.ID] = true
			switch c.Type {
			case "action-status":
				if !reports[c.Action] || c.Data != "" || c.Text != "" || c.Document != "" || c.Height != 0 || len(c.Fields)+len(c.Columns) != 0 {
					return bad
				}
			case "text":
				if c.Action != "" || len(c.Fields)+len(c.Columns) != 0 || c.Document != "" || c.Height != 0 {
					return bad
				}
			case "table":
				if c.Data == "" || len(c.Columns) == 0 || len(c.Columns) > 12 || c.Action != "" || len(c.Fields) != 0 || c.Document != "" || c.Height != 0 {
					return bad
				}
				keys := map[string]bool{}
				for _, column := range c.Columns {
					if column.WarningEmphasis && column.Warning == "" || column.Warning != "" && !identifier.MatchString(column.Warning) || !identifier.MatchString(column.Key) || keys[column.Key] || !textOK(column.Label, 100, false) {
						return bad
					}
					keys[column.Key] = true
				}
			case "form", "button":
				if c.Action == "" || c.Document != "" || c.Height != 0 || c.Type == "button" && c.Data != "" || len(c.Columns) != 0 || len(c.Fields) > 16 || c.Type == "button" && len(c.Fields) != 0 {
					return bad
				}
				fields := map[string]bool{}
				for _, field := range c.Fields {
					if !textOK(field.Section, 100, true) || !identifier.MatchString(field.ID) || fields[field.ID] || field.Type == "select" && !identifier.MatchString(field.Options) || field.Type != "select" && field.Options != "" || !textOK(field.Label, 100, false) || !slices.Contains([]string{"text", "number", "checkbox", "select"}, field.Type) {
						return bad
					}
					fields[field.ID] = true
				}
			case "custom":
				if c.Document != "ui/"+view.ID+"-"+c.ID+".html" || c.Height < 120 || c.Height > 1200 || c.Action != "" || c.Data != "" || c.Text != "" || len(c.Fields)+len(c.Columns) != 0 {
					return bad
				}
			default:
				return bad
			}
		}
	}
	return nil
}

func (m Manifest) previewAction(action string) bool {
	for _, view := range m.Views {
		for _, component := range view.Components {
			if component.PreviewAction != "" && component.PreviewAction == action {
				return true
			}
		}
	}
	return false
}
