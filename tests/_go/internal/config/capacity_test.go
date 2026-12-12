package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiskReserveHasSafeDefaultsAndEnvironmentPriority(t *testing.T) {
	for _, test := range []struct {
		value string
		want  uint32
		valid bool
	}{
		{"", 256, true}, {"0", 0, true}, {"1", 1, true}, {"256", 256, true}, {"1048576", 1048576, true},
		{"-1", 0, false}, {"1048577", 0, false}, {"not-a-number", 0, false}, {"99999999999999999999999", 0, false},
	} {
		t.Run(test.value, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".env")
			if err := os.WriteFile(path, []byte("PIPED_MIN_FREE_DISK_MIB="+test.value+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			settings, err := LoadSettings(path)
			if (err == nil) != test.valid {
				t.Fatal("invalid reserve accepted", err)
			}
			if test.valid && settings.MinimumFreeDiskMiB != test.want {
				t.Fatal("wrong reserve", settings.MinimumFreeDiskMiB)
			}
			t.Setenv("PIPED_MIN_FREE_DISK_MIB", "512")
			settings, err = LoadSettings(path)
			if err != nil || settings.MinimumFreeDiskMiB != 512 {
				t.Fatal("process value did not override file", err)
			}
		})
	}
	path := filepath.Join(t.TempDir(), ".env")
	if err := GenerateEnv(path); err != nil {
		t.Fatal(err)
	}
	settings, err := LoadFileConfiguration(path)
	if err != nil || settings.MinimumFreeDiskMiB != 256 {
		t.Fatal("generated defaults differ", err)
	}
	t.Setenv("PIPED_MIN_FREE_DISK_MIB", "0")
	settings, document, err := LoadConfigurationDocument(path)
	defer clear(document)
	if err != nil || settings.MinimumFreeDiskMiB != 0 {
		t.Fatal(err)
	}
	frozen := filepath.Join(t.TempDir(), "frozen.env")
	if err := os.WriteFile(frozen, document, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_MIN_FREE_DISK_MIB", "256")
	saved, err := LoadFileConfiguration(frozen)
	if err != nil || saved.MinimumFreeDiskMiB != 0 {
		t.Fatal("restore lost the explicit operator exception", err)
	}
}
