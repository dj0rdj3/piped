package config

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvGenerationAndLoading(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := GenerateEnv(path); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Fatal("key file is not private")
	}
	v, err := LoadConfiguration(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := GenerateEnv(path); err == nil {
		t.Fatal("overwrote existing key")
	}
	v2, err := LoadConfiguration(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v2.Vault.Open("test", v.Vault.Seal("test", []byte("saved"))); err != nil {
		t.Fatal("key changed")
	}
	link := filepath.Join(filepath.Dir(path), "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfiguration(link); err == nil {
		t.Fatal("accepted symlink")
	}
	if err := GenerateEnv(link); err == nil {
		t.Fatal("overwrote symlink")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfiguration(path); err == nil {
		t.Fatal("accepted readable key file")
	}
	if _, err := LoadConfiguration(filepath.Dir(path)); err == nil {
		t.Fatal("accepted directory")
	}
	if _, err := LoadConfiguration(path + "missing"); err == nil {
		t.Fatal("accepted missing key")
	}
}

func TestEnvFormatAndSanitizedErrors(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{71}, 32))
	for _, body := range []string{"PIPED_ENCRYPTION_KEY=" + key + "\n", "# Deployment key\r\n\n PIPED_ENCRYPTION_KEY = '" + key + "'\r\n", "PIPED_ENCRYPTION_KEY=\"" + key + "\""} {
		path := filepath.Join(t.TempDir(), ".env")
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfiguration(path); err != nil {
			t.Fatalf("valid format rejected: %v", err)
		}
	}
	for _, body := range []string{"", "# empty", "PIPED_ENCRYPTION_KEY=", "PIPED_ENCRYPTION_KEY=secret-value", "PIPED_ENCRYPTION_KEY=" + key + "\nPIPED_ENCRYPTION_KEY=" + key, "OTHER=secret-value", "export PIPED_ENCRYPTION_KEY=" + key, "PIPED_ENCRYPTION_KEY=$(echo secret-value)", strings.Repeat("x", 4097), "PIPED_ENCRYPTION_KEY=" + base64.StdEncoding.EncodeToString(make([]byte, 16))} {
		path := filepath.Join(t.TempDir(), ".env")
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadConfiguration(path)
		if err == nil {
			t.Fatal("invalid env accepted")
		}
		if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "secret-value") {
			t.Fatal("error exposes secret")
		}
	}
}

func TestExecutionRetentionConfiguration(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{71}, 32))
	for _, fixture := range []struct {
		setting string
		days    int
		valid   bool
	}{
		{"", 30, true}, {"PIPED_LOG_RETENTION_DAYS=\n", 30, true}, {"PIPED_LOG_RETENTION_DAYS=30\n", 30, true},
		{"PIPED_LOG_RETENTION_DAYS=7\n", 7, true},
		{"PIPED_LOG_RETENTION_DAYS=1\n", 1, true}, {"PIPED_LOG_RETENTION_DAYS=36500\n", 36500, true},
		{"PIPED_LOG_RETENTION_DAYS=0", 0, false}, {"PIPED_LOG_RETENTION_DAYS=-1", 0, false},
		{"PIPED_LOG_RETENTION_DAYS=secret-value", 0, false}, {"PIPED_LOG_RETENTION_DAYS=36501", 0, false},
		{"PIPED_LOG_RETENTION_DAYS=7\nPIPED_LOG_RETENTION_DAYS=8", 0, false},
	} {
		path := filepath.Join(t.TempDir(), ".env")
		if err := os.WriteFile(path, []byte("PIPED_ENCRYPTION_KEY="+key+"\n"+fixture.setting), 0600); err != nil {
			t.Fatal(err)
		}
		configuration, err := LoadConfiguration(path)
		if !fixture.valid {
			if err == nil {
				t.Fatal("invalid retention accepted")
			}
			if strings.Contains(err.Error(), "secret-value") {
				t.Fatal("setting leaked")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if configuration.LogRetentionDays != fixture.days {
			t.Fatalf("retention=%d want=%d", configuration.LogRetentionDays, fixture.days)
		}
	}
}
