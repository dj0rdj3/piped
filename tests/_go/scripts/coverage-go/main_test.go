package main

import (
	"os"
	"path/filepath"
	"testing"
)

func profile(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUnionPreservesUnloadedSourcesAndProfileSpecificBlocks(t *testing.T) {
	production := profile(t, "production.out", "mode: set\napp/shared.go:1.1,3.2 2 1\napp/shared.go:4.1,5.2 1 0\napp/production.go:1.1,2.2 1 0\n")
	development := profile(t, "development.out", "mode: atomic\napp/shared.go:1.1,3.2 2 0\napp/shared.go:4.1,5.2 1 7\napp/development.go:1.1,2.2 1 1\n")
	database := profile(t, "database.out", "mode: count\napp/production.go:1.1,2.2 1 5\napp/unloaded.go:1.1,2.2 3 0\n")
	data, err := mergeProfiles([]string{production, development, database})
	if err != nil {
		t.Fatal(err)
	}
	want := "mode: set\napp/development.go:1.1,2.2 1 1\napp/production.go:1.1,2.2 1 1\napp/shared.go:1.1,3.2 2 1\napp/shared.go:4.1,5.2 1 1\napp/unloaded.go:1.1,2.2 3 0\n"
	if string(data) != want {
		t.Fatalf("merged coverage changed the independent inventory or double-counted statements:\n%s", data)
	}
}

func TestInvalidOrInconsistentProfilesCannotProduceAReport(t *testing.T) {
	valid := profile(t, "valid.out", "mode: set\napp/file.go:1.1,2.2 1 1\n")
	for name, body := range map[string]string{
		"empty": "", "mode": "mode: unsupported\n", "block": "mode: set\ninvalid\n",
		"overflow":     "mode: set\napp/file.go:1.1,2.2 9999999999999999999999999999 0\n",
		"inconsistent": "mode: set\napp/file.go:1.1,2.2 2 0\n",
		"moved source": "mode: set\napp/file.go:2.1,3.2 1 1\n",
		"added branch": "mode: set\napp/file.go:1.1,2.2 1 1\napp/file.go:3.1,4.2 1 1\n",
	} {
		t.Run(name, func(t *testing.T) {
			if data, err := mergeProfiles([]string{valid, profile(t, name, body)}); err == nil || data != nil {
				t.Fatal("invalid coverage was accepted")
			}
		})
	}
	if _, err := mergeProfiles(nil); err == nil {
		t.Fatal("missing profiles accepted")
	}
	if _, err := mergeProfiles([]string{filepath.Join(t.TempDir(), "missing.out")}); err == nil {
		t.Fatal("missing profile accepted")
	}
}

func TestCompleteCoverageGateRejectsAnyExecutableGap(t *testing.T) {
	for _, body := range []string{
		"mode: set\n",
		"mode: set\napp/file.go:1.1,2.2 0 0\n",
		"mode: set\napp/loaded.go:1.1,2.2 1 1\napp/unloaded.go:1.1,2.2 1 0\n",
		"mode: set\napp/shared.go:1.1,2.2 3 0\n",
	} {
		data, err := mergeProfiles([]string{profile(t, "gap.out", body)})
		if err != nil {
			t.Fatal(err)
		}
		if err := requireComplete(data); err == nil {
			t.Fatal("coverage gate accepted uncovered executable source")
		}
	}
	data, err := mergeProfiles([]string{profile(t, "complete.out", "mode: set\napp/file.go:1.1,2.2 3 1\napp/file.go:3.1,3.2 0 0\n")})
	if err != nil {
		t.Fatal(err)
	}
	if err := requireComplete(data); err != nil {
		t.Fatal("complete executable coverage rejected", err)
	}
}
