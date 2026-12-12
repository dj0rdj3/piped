// Command fixture serves only disposable browser-security test data.
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"piped/internal/auth"
	"piped/internal/credentials"
	"piped/internal/httpserver"
	"piped/internal/plugins"
	"piped/internal/secrets"
	"piped/internal/store"
	"piped/web"
)

//go:embed custom.html
var customDocument []byte

//go:embed custom.js
var customScript []byte

//go:embed custom-driver.js
var customDriver []byte

//go:embed probe.html
var probeDocument []byte

//go:embed probe.js
var probeScript []byte

//go:embed browser-driver.js
var browserDriver []byte

type actionObservation struct {
	Action string          `json:"action"`
	Status int             `json:"status"`
	Result json.RawMessage `json:"result"`
}

type observations struct {
	mu        sync.Mutex
	Events    map[string]int             `json:"events"`
	Documents []map[string]string        `json:"documents"`
	Actions   []actionObservation        `json:"actions"`
	Reports   map[string]json.RawMessage `json:"reports"`
}

func (o *observations) event(name string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.Events[name]++
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	directory, err := os.MkdirTemp("", "piped-browser-fixture-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	code, err := os.ReadFile("/work/guest.wasm")
	if err != nil {
		return err
	}
	vue, err := os.ReadFile("/work/vue.js")
	if err != nil {
		return err
	}
	manifest := plugins.Manifest{
		API: 1, ID: "browser-fixture", Name: "Browser isolation fixture", Version: "1", Configurations: true, ConfigurationSync: "inspect",
		Backend: "backend.wasm", Capabilities: []string{"secrets:read", "storage:read", "storage:write", "http:request", "schedule:write"}, Reports: []string{"echo", "inspect"}, Secrets: []string{"address", "token-username", "token"}, Actions: []string{"echo", "inspect", "unknown", "secret", "files", "native-options", "connection-check", "preview-options"},
		ConnectionTest:     "connection-check",
		Connections:        []plugins.Connection{{ID: "provider", OriginSecret: "address", AuthorizationSecret: "token", AuthorizationUsernameSecret: "token-username", AuthorizationSeparator: "=", AuthorizationPrefix: "PVEAPIToken=", Paths: []string{"/inventory"}, InsecureSkipVerify: true}},
		SecretPlaceholders: map[string]string{"address": "https://pve.example.com:8006", "token-username": "user@realm!token-name", "token": "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"},
		Views: []plugins.View{{
			ID: "main", Title: "Main",
			Components: []plugins.Component{
				{ID: "custom", Type: "custom", Label: "Browser isolation probes", Document: "ui/main-custom.html", Height: 500},
				{ID: "native", Type: "button", Label: "Check native action", Action: "unknown"},
				{ID: "result", Type: "text", Label: "Native capability denied", Data: "denied"},
				{ID: "echo", Type: "form", Label: "Run native echo", Action: "echo", Fields: []plugins.Field{
					{ID: "value", Label: "Echo value", Type: "text", Required: true},
				}},
			},
		}},
	}
	native := append([]plugins.Component(nil), manifest.Views[0].Components[1:]...)
	native[2].Data = "settings"
	native[2].Fields = append(native[2].Fields, plugins.Field{ID: "credential", Label: "SSH credential", Type: "select", Options: "credentials", Required: true})
	native = append(native, plugins.Component{ID: "last-sync", Type: "action-status", Label: "Last sync", Action: "echo"})
	manifest.Views = append(manifest.Views, plugins.View{ID: "native", Title: "Native options", Load: "native-options", Components: native})
	manifest.Views = append(manifest.Views, plugins.View{ID: "workflow", Title: "Import options", Load: "native-options", Components: []plugins.Component{
		{ID: "options", Type: "form", Label: "Save and sync", CleanLabel: "Sync", Action: "echo", AfterAction: "inspect", PreviewAction: "preview-options", SaveConnection: true, ConnectionPreviewLabel: "Test connection and preview", Data: "settings", Fields: []plugins.Field{{ID: "value", Type: "text", Label: "Import name", Required: true}}},
		{ID: "result", Type: "text", Label: "Imported options", Data: "input"},
		{ID: "inventory", Type: "table", Label: "Import preview", Data: "inventory", Columns: []plugins.Column{{Key: "name", Label: "Name"}, {Key: "address", Label: "Address"}}},
	}})
	metadata, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for name, data := range map[string][]byte{
		"manifest.json": metadata, "backend.wasm": code,
		"ui/main-custom.html": scriptDocument(scriptDocument(customDocument, vue), customScript),
	} {
		entry, err := writer.Create(name)
		if err != nil {
			return err
		}
		if _, err := entry.Write(data); err != nil {
			return err
		}
	}
	if err := writer.Close(); err != nil {
		return err
	}
	packages := filepath.Join(directory, "packages")
	if err := os.Mkdir(packages, 0700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(packages, "fixture.piped-plugin"), archive.Bytes(), 0600); err != nil {
		return err
	}
	digest := sha256.Sum256(archive.Bytes())
	db, err := store.OpenDatabase(ctx, store.Config{Driver: "sqlite", Path: filepath.Join(directory, "fixture.db")})
	if err != nil {
		return err
	}
	defer db.Close()
	authentication := auth.New(db)
	if _, err := authentication.InitAdmin(ctx, "browser-check", "plugin-browser-test-password"); err != nil {
		return err
	}
	vault, _ := secrets.New(bytes.Repeat([]byte{41}, 32))
	credentialService, err := credentials.New(ctx, db, vault)
	if err != nil {
		return err
	}
	manager, err := plugins.New(ctx, plugins.Config{Store: db, Vault: vault, DataDirectory: filepath.Join(directory, "plugin-data"), Directory: packages, Approvals: map[string]string{"browser-fixture": hex.EncodeToString(digest[:])}, Authorize: db.Authorize})
	if err != nil {
		return err
	}
	defer manager.Close()
	assets, err := web.Assets()
	if err != nil {
		return err
	}
	app, err := httpserver.New(authentication, httpserver.Config{Listen: "127.0.0.1:9095", Origin: "http://127.0.0.1:9095", Development: true, Credentials: credentialService, Plugins: manager, Assets: assets})
	if err != nil {
		return err
	}
	observed := &observations{Events: map[string]int{}, Documents: []map[string]string{}, Actions: []actionObservation{}, Reports: map[string]json.RawMessage{}}
	probe := scriptDocument(probeDocument, probeScript)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/fixture/browser-driver.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(browserDriver)
		case strings.HasPrefix(r.URL.Path, "/fixture/browser-result/") && r.Method == http.MethodPost:
			engine := strings.TrimPrefix(r.URL.Path, "/fixture/browser-result/")
			if engine != "firefox" && engine != "webkit" {
				http.NotFound(w, r)
				return
			}
			var result json.RawMessage
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&result); err != nil {
				http.Error(w, "invalid browser result", http.StatusBadRequest)
				return
			}
			observed.mu.Lock()
			observed.Reports[engine] = result
			observed.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(r.URL.Path, "/fixture/browser-start/"):
			engine := strings.TrimPrefix(r.URL.Path, "/fixture/browser-start/")
			if engine != "firefox" && engine != "webkit" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, "<!doctype html><script defer src=\"/fixture/browser-driver.js?engine=%s\"></script>", engine)
		case r.URL.Path == "/plugins" && (r.URL.Query().Get("fixture-browser") == "firefox" || r.URL.Query().Get("fixture-browser") == "webkit"):
			// Inject only a trusted test driver. Preserve the actual application bundle
			// and all response security headers; no platform feature is polyfilled.
			response := httptest.NewRecorder()
			app.ServeHTTP(response, r)
			script := fmt.Sprintf("<script defer src=\"/fixture/browser-driver.js?engine=%s\"></script></head>", r.URL.Query().Get("fixture-browser"))
			body := bytes.Replace(response.Body.Bytes(), []byte("</head>"), []byte(script), 1)
			response.Header().Del("Content-Length")
			writeResponse(w, response, body)
		case r.URL.Path == "/fixture/stats":
			observed.mu.Lock()
			defer observed.mu.Unlock()
			if r.URL.Query().Get("reset") == "1" {
				observed.Events = map[string]int{}
				observed.Documents = []map[string]string{}
				observed.Actions = []actionObservation{}
				observed.Reports = map[string]json.RawMessage{}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(observed)
		case strings.HasPrefix(r.URL.Path, "/fixture/probe/"):
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			if strings.HasSuffix(r.URL.Path, "/restricted") {
				w.Header().Set("Connection-Allowlist", "()")
			}
			_, _ = w.Write(probe)
		default:
			if strings.HasPrefix(r.URL.Path, "/api/plugins/browser-fixture/actions/") {
				response := httptest.NewRecorder()
				app.ServeHTTP(response, r)
				observed.mu.Lock()
				observed.Actions = append(observed.Actions, actionObservation{
					Action: strings.TrimPrefix(r.URL.Path, "/api/plugins/browser-fixture/actions/"),
					Status: response.Code, Result: append(json.RawMessage(nil), response.Body.Bytes()...),
				})
				observed.mu.Unlock()
				writeResponse(w, response, response.Body.Bytes())
				return
			}
			if strings.Contains(r.URL.Path, "/views/") {
				observed.mu.Lock()
				observed.Documents = append(observed.Documents, map[string]string{"requirement": r.Header.Get("Sec-Required-Connection-Allowlist"), "destination": r.Header.Get("Sec-Fetch-Dest")})
				observed.mu.Unlock()
				response := httptest.NewRecorder()
				app.ServeHTTP(response, r)
				body := response.Body.Bytes()
				if response.Code == http.StatusOK {
					_, policy, _ := strings.Cut(response.Header().Get("Content-Security-Policy"), "'nonce-")
					nonce, _, _ := strings.Cut(policy, "'")
					driver := append([]byte("<script nonce=\""+nonce+"\">"), customDriver...)
					driver = append(driver, []byte("</script></body>")...)
					body = bytes.Replace(body, []byte("</body>"), driver, 1)
				}
				writeResponse(w, response, body)
				return
			}
			app.ServeHTTP(w, r)
		}
	})
	sink := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observed.event(r.URL.Path)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("loopback canary"))
	})
	servers := []*http.Server{{Addr: "127.0.0.1:9095", Handler: handler, ReadHeaderTimeout: 5 * time.Second}, {Addr: "127.0.0.1:9096", Handler: sink, ReadHeaderTimeout: 5 * time.Second}}
	for _, server := range servers {
		listener, err := net.Listen("tcp", server.Addr)
		if err != nil {
			return err
		}
		defer listener.Close()
		go func() {
			if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintln(os.Stderr, err)
				stop()
			}
		}()
		defer server.Close()
	}
	udp, err := net.ListenPacket("udp4", "127.0.0.1:9097")
	if err != nil {
		return err
	}
	defer udp.Close()
	go func() {
		buffer := make([]byte, 2048)
		for {
			n, address, err := udp.ReadFrom(buffer)
			if err != nil {
				return
			}
			observed.event("stun")
			peer, ok := address.(*net.UDPAddr)
			if !ok || n < 20 || binary.BigEndian.Uint32(buffer[4:8]) != 0x2112a442 {
				continue
			}
			ip := peer.IP.To4()
			if ip == nil {
				continue
			}
			response := make([]byte, 32)
			copy(response[4:20], buffer[4:20])
			binary.BigEndian.PutUint16(response, 0x0101)
			binary.BigEndian.PutUint16(response[2:], 12)
			binary.BigEndian.PutUint16(response[20:], 0x0020)
			binary.BigEndian.PutUint16(response[22:], 8)
			response[25] = 1
			binary.BigEndian.PutUint16(response[26:], uint16(peer.Port)^0x2112)
			for i := range 4 {
				response[28+i] = ip[i] ^ buffer[4+i]
			}
			_, _ = udp.WriteTo(response, address)
		}
	}()
	fmt.Println("Browser fixture ready")
	<-ctx.Done()
	return nil
}

func scriptDocument(markup, script []byte) []byte {
	var document bytes.Buffer
	document.Write(markup)
	document.WriteString("<script>")
	document.Write(script)
	document.WriteString("</script>")
	return document.Bytes()
}

func writeResponse(w http.ResponseWriter, response *httptest.ResponseRecorder, body []byte) {
	for name, values := range response.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(response.Code)
	_, _ = w.Write(body)
}
