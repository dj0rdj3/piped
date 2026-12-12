package httpserver

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"piped/internal/credentials"
	"piped/internal/execution"
	"piped/internal/hosts"
	"piped/internal/jobs"
	"piped/internal/notifications"
	"piped/internal/plugins"
	"piped/internal/store"
)

func contractSource(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "lib", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestBrowserJSONContractsCoverPublicHandlers(t *testing.T) {
	s := &Server{config: Config{Credentials: &credentials.Service{}, Hosts: &hosts.Service{}, Jobs: &jobs.Service{},
		Notifications: &notifications.Service{}, Plugins: &plugins.Manager{}, Executions: &execution.Engine{}}}
	want := map[string]bool{}
	for _, route := range s.resourceRoutes() {
		want[route.Method+" "+route.Path] = true
	}
	// Session, updater and anonymous probes are registered outside the shared
	// resource catalog. HTML documents and WebSocket upgrades are not JSON APIs.
	server, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile(`HandleFunc\("(GET|POST|PUT|PATCH|DELETE) /api([^" ]+)"`).FindAllStringSubmatch(string(server), -1) {
		if strings.Contains(match[2], "/views/") || strings.HasSuffix(match[2], "/terminal") {
			continue
		}
		want[match[1]+" "+match[2]] = true
	}
	got := map[string]bool{}
	for _, match := range regexp.MustCompile(`'((?:GET|POST|PUT|PATCH|DELETE) /[^']+)'\s*:`).FindAllStringSubmatch(contractSource(t, "api-contracts.d.ts"), -1) {
		if got[match[1]] {
			t.Fatal("duplicate frontend method/path contract", match[1])
		}
		got[match[1]] = true
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("frontend JSON contract route drift:\nactual: %v\nhandlers: %v", got, want)
	}
}

func TestFrontendTransportFieldsMatchPublicGoValues(t *testing.T) {
	for _, entry := range []struct {
		file, name string
		value      any
	}{
		{"api-contracts.d.ts", "HostInput", hosts.Input{}},
		{"api-contracts.d.ts", "JobInput", jobs.Input{}},
		{"api-contracts.d.ts", "NotificationInput", notifications.Input{}},
		{"api-contracts.d.ts", "PluginConnectionInput", struct {
			Version int64 `json:"version"`
			plugins.ConnectionChanges
		}{}},
		{"api-contracts.d.ts", "RuntimeStatus", execution.RuntimeStatus{}},
		{"contracts.d.ts", "User", store.User{}},
		{"contracts.d.ts", "UserSettings", store.UserSettings{}},
		{"contracts.d.ts", "Host", store.Host{}},
		{"contracts.d.ts", "Credential", store.Credential{}},
		{"contracts.d.ts", "Job", store.Job{}},
		{"contracts.d.ts", "NotificationTarget", store.NotificationTarget{}},
		{"contracts.d.ts", "APIKey", store.APIKey{}},
		{"contracts.d.ts", "Run", store.Run{}},
		{"contracts.d.ts", "RunHost", store.RunHost{}},
		{"contracts.d.ts", "RunView", execution.RunView{}},
		{"contracts.d.ts", "OutputPage", execution.OutputPage{}},
		{"contracts.d.ts", "PluginPackage", plugins.Package{}},
		{"contracts.d.ts", "PluginSecrets", store.PluginSecrets{}},
		{"contracts.d.ts", "PluginReport", store.PluginActionReport{}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			source := contractSource(t, entry.file)
			start := strings.Index(source, "export interface "+entry.name+" {")
			if start < 0 {
				t.Fatal("missing frontend transport interface", entry.name)
			}
			end := strings.Index(source[start:], "\n}")
			if end < 0 {
				t.Fatal("unterminated frontend interface")
			}
			var actual []string
			for _, field := range regexp.MustCompile(`(?m)^  ([a-z_][a-z0-9_]*)\??:`).FindAllStringSubmatch(source[start:start+end], -1) {
				actual = append(actual, field[1])
			}
			expected := jsonFields(reflect.TypeOf(entry.value))
			slices.Sort(actual)
			slices.Sort(expected)
			if !slices.Equal(actual, expected) {
				t.Fatalf("public JSON fields drifted: frontend %v, Go %v", actual, expected)
			}
		})
	}
}

func jsonFields(value reflect.Type) []string {
	var fields []string
	for index := 0; index < value.NumField(); index++ {
		field := value.Field(index)
		if field.Anonymous {
			fields = append(fields, jsonFields(field.Type)...)
			continue
		}
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name != "" && name != "-" && field.IsExported() {
			fields = append(fields, name)
		}
	}
	return fields
}
