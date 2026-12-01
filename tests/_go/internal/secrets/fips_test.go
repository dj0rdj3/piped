package secrets

import (
	"bytes"
	"context"
	"crypto/fips140"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestVaultRefusesUnavailableCryptographicMode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.run=^TestVaultFIPSModeHelper$")
	if testing.CoverMode() != "" && os.Getenv("GOCOVERDIR") != "" {
		command.Args = append(command.Args, "-test.gocoverdir="+os.Getenv("GOCOVERDIR"))
	}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GODEBUG=") && !strings.HasPrefix(entry, "PIPED_TEST_FIPS_VAULT=") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, "GODEBUG=fips140=only", "PIPED_TEST_FIPS_VAULT=1")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("vault cryptographic-mode contract failed: %v: %s", err, output)
	}
	if !bytes.Contains(output, []byte("--- PASS: TestVaultFIPSModeHelper")) {
		t.Fatal("cryptographic-mode helper did not run")
	}
}

func TestVaultFIPSModeHelper(t *testing.T) {
	if os.Getenv("PIPED_TEST_FIPS_VAULT") != "1" {
		return
	}
	if !fips140.Enforced() {
		t.Fatal("fixture did not enable FIPS-only enforcement")
	}
	if vault, err := New(bytes.Repeat([]byte{42}, 32)); err == nil || vault != nil {
		t.Fatal("disallowed GCM mode silently initialized or downgraded encryption")
	}
}
