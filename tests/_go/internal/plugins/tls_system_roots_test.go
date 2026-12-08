package plugins

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOperatorTrustNeverSilentlyReplacesUnavailableSystemRoots(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.run=^TestUnavailableSystemRootsHelper$")
	if testing.CoverMode() != "" && os.Getenv("GOCOVERDIR") != "" {
		command.Args = append(command.Args, "-test.gocoverdir="+os.Getenv("GOCOVERDIR"))
	}
	command.Env = append(os.Environ(), "PIPED_TEST_UNAVAILABLE_SYSTEM_ROOTS=1")
	output, err := command.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "--- PASS: TestUnavailableSystemRootsHelper") {
		t.Fatal("system trust failure contract did not pass", err, string(output))
	}
}

func TestUnavailableSystemRootsHelper(t *testing.T) {
	if os.Getenv("PIPED_TEST_UNAVAILABLE_SYSTEM_ROOTS") != "1" {
		return
	}
	// A directory used as a certificate file returns EISDIR even under root.
	t.Setenv("SSL_CERT_FILE", t.TempDir())
	t.Setenv("SSL_CERT_DIR", t.TempDir())
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	server.Close()
	filename := filepath.Join(t.TempDir(), "valid-operator.pem")
	if err := os.WriteFile(filename, certificate, 0600); err != nil {
		t.Fatal(err)
	}
	if roots, err := trustedRoots(filename); err == nil || roots != nil {
		t.Fatal("unavailable system trust was silently replaced by operator roots", err)
	}
}
