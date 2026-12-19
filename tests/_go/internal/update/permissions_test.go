package update

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativePermissionProblemsRemainVisibleAndBlockUpdates(t *testing.T) {
	for _, scenario := range []struct {
		name, message     string
		binary, directory os.FileMode
	}{
		{"group-writable executable", "executable permissions", 0775, 0755},
		{"world-writable executable", "executable permissions", 0757, 0755},
		{"non-executable binary", "executable access permissions", 0644, 0755},
		{"group-writable directory", "installation directory permissions", 0755, 0775},
		{"world-writable directory", "installation directory permissions", 0755, 0757},
		{"read-only directory", "cannot write to its installation directory", 0755, 0555},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			n := nativeFixture(t)
			directory := filepath.Dir(n.binary)
			t.Cleanup(func() { _ = os.Chmod(directory, 0700) })
			if err := os.Chmod(n.binary, scenario.binary); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(directory, scenario.directory); err != nil {
				t.Fatal(err)
			}
			agent := newAgent(n, privateDirectory(t))
			agent.status.Phase, agent.status.Message = "complete", "Previous update completed."
			checks := 0
			agent.checker.client = fixtureHTTP(t, func(*http.Request) (int, string) {
				checks++
				return 200, `[{"tag_name":"v1.1.0"}]`
			})
			handler := agent.handler(context.Background())
			client := NewClient(t.TempDir(), "v1.0.0")
			client.client.Transport = transportFunc(func(request *http.Request) (*http.Response, error) {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response.Result(), nil
			})
			status, err := client.Status(context.Background())
			if err != nil || status.Managed || status.Current != "v1.0.0" || status.Available.Version != "v1.1.0" || status.Phase != "idle" || !strings.Contains(status.Message, scenario.message) || strings.Contains(status.Message, directory) || checks != 1 {
				t.Fatal("permission failure lost its diagnosis or release notification", status, err, checks)
			}
			if agent.start(context.Background(), "v1.1.0") {
				agent.wg.Wait()
				t.Fatal("permission-blocked installation admitted an update")
			}
			if err := os.Chmod(n.binary, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(directory, 0755); err != nil {
				t.Fatal(err)
			}
			status, err = client.Status(context.Background())
			if err != nil || !status.Managed || status.Message != "" || status.Available.Version != "v1.1.0" || checks != 1 {
				t.Fatal("corrected permissions required restarting the supervisor or lost the cached release", status, err, checks)
			}
		})
	}
}

func TestPermissionDiagnosisSurvivesAnUnavailableReleaseService(t *testing.T) {
	n := nativeFixture(t)
	if err := os.Chmod(n.binary, 0775); err != nil {
		t.Fatal(err)
	}
	agent := newAgent(n, privateDirectory(t))
	agent.checker.client = fixtureHTTP(t, func(*http.Request) (int, string) { return 503, "private upstream failure" })
	response := httptest.NewRecorder()
	agent.handler(context.Background()).ServeHTTP(response, httptest.NewRequest("GET", "/status", nil))
	if response.Code != 200 || !strings.Contains(response.Body.String(), "executable permissions") || strings.Contains(response.Body.String(), "private") || agent.snapshot().Managed {
		t.Fatal("upstream failure hid the actionable permission diagnosis", response.Code, response.Body.String())
	}
}

func TestNativeDirectoryPermissionChecksRejectUnsafeLayouts(t *testing.T) {
	directory := t.TempDir()
	if err := nativeDirectoryPermissions(filepath.Join(directory, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing directory was misreported as a permission problem", err)
	}
	file := filepath.Join(directory, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "link")
	if err := os.Symlink(directory, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, link} {
		if err := nativeDirectoryPermissions(path); !errors.Is(err, errDirectoryPermissions) {
			t.Fatal("unsafe executable directory was accepted", path, err)
		}
	}
}

func TestNativeUnsafeExecutableIsNeverExecutedDuringPermissionDiagnosis(t *testing.T) {
	n := nativeFixture(t)
	marker := filepath.Join(t.TempDir(), "executed")
	if err := os.WriteFile(n.binary, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(n.binary, 0775); err != nil {
		t.Fatal(err)
	}
	metadata, err := n.Current(context.Background())
	if !errors.Is(err, errBinaryPermissions) || metadata.Version != "v1.0.0" {
		t.Fatal("unsafe binary lost the running supervisor identity", metadata, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("permission diagnosis executed the unsafe binary", err)
	}
}
