package recovery

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"piped/internal/capacity"
	"piped/internal/store"
)

type recoveryCapacityGuard struct{}

func (recoveryCapacityGuard) State() capacity.State {
	return capacity.State{Known: true, Limited: true, MinimumMiB: 1048576}
}

func TestRecoveryStoragePressurePreservesSourceAndCleansUnpublishedStages(t *testing.T) {
	source, _ := installationDatabase(t, "sqlite", "")
	destination := t.TempDir()
	archive := filepath.Join(destination, "installation.piped-backup")
	password := []byte("isolated storage pressure fixture")
	pressure := capacity.WithMonitor(context.Background(), recoveryCapacityGuard{})
	if err := Export(pressure, source, archive, "development", password); !errors.Is(err, capacity.ErrLimited) {
		t.Fatal("export ignored destination reserve", err)
	}
	if entries, err := os.ReadDir(destination); err != nil || len(entries) != 0 {
		t.Fatal("failed export retained partial files", entries, err)
	}
	if err := Export(context.Background(), source, archive, "development", password); err != nil {
		t.Fatal("failed export changed its source installation", err)
	}
	original, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	target := filepath.Join(parent, "restored", ".env")
	if err := Restore(pressure, archive, target, password, store.Config{Driver: "sqlite"}); !errors.Is(err, capacity.ErrLimited) {
		t.Fatal("restore ignored destination reserve", err)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Fatal("failed restore published or retained staging data", entries, err)
	}
	if retained, err := os.ReadFile(archive); err != nil || !bytes.Equal(retained, original) {
		t.Fatal("failed restore modified encrypted source", err)
	}
	if err := Restore(context.Background(), archive, target, password, store.Config{Driver: "sqlite"}); err != nil {
		t.Fatal("restore was not repeatable after pressure failure", err)
	}
}
