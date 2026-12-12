package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"piped/internal/capacity"
)

type storageCapacity struct {
	limited bool
	minimum uint32
}

func (state storageCapacity) State() capacity.State {
	return capacity.State{Known: true, Limited: state.limited, MinimumMiB: state.minimum, AvailableMiB: uint64(state.minimum) + 1024}
}

func TestDiskPressurePreservesExistingPluginFilesAndRejectsInlineAndStreamingReplacement(t *testing.T) {
	for _, mode := range []string{"cached pressure", "destination reserve"} {
		t.Run(mode, func(t *testing.T) {
			m, call, ctx, module := streamFixture(t)
			root := call.entry.storage
			if err := root.WriteFile("retained", []byte("previous durable data"), 0600); err != nil {
				t.Fatal(err)
			}
			monitor := storageCapacity{limited: true, minimum: 256}
			if mode == "destination reserve" {
				monitor = storageCapacity{minimum: ^uint32(0)}
			}
			guarded := capacity.WithMonitor(ctx, monitor)
			input, _ := json.Marshal(map[string]any{"name": "retained", "data": []byte("replacement")})
			if _, err := m.storageCall(guarded, call, "storage.write", input); !errors.Is(err, errStorage) {
				t.Fatal("disk pressure allowed inline replacement", err)
			}
			handle := streamControl(t, m, call, ctx, "storage.open-write", map[string]string{"name": "retained"})
			if !module.Memory().Write(0, []byte("replacement")) {
				t.Fatal("fixture memory")
			}
			if count := m.fileIO(guarded, module, 2, handle, 0, 11); count != -1 {
				t.Fatal("disk pressure allowed streaming replacement", count)
			}
			if !call.streams[handle].failed {
				t.Fatal("failed stream remained committable")
			}
			if err := commitFileStream(ctx, call, call.streams[handle]); err == nil {
				t.Fatal("partial file committed after disk failure")
			}
			if err := call.closeStream(handle); err != nil {
				t.Fatal(err)
			}
			previous, err := root.ReadFile("retained")
			if err != nil || string(previous) != "previous durable data" {
				t.Fatal("failed replacement changed prior data", string(previous), err)
			}
			read, _ := json.Marshal(map[string]string{"name": "retained"})
			if _, err := m.storageCall(guarded, call, "storage.read", read); err != nil {
				t.Fatal("pressure blocked recovery reads", err)
			}
			if _, err := m.storageCall(guarded, call, "storage.delete", read); err != nil {
				t.Fatal("pressure blocked freeing space", err)
			}
			if _, err := os.Stat(filepath.Join(root.Name(), "retained")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("cleanup did not free the retained file", err)
			}
		})
	}
}

func TestPluginCapacityErrorsUseTheManagerContext(t *testing.T) {
	m, call, ctx, _ := streamFixture(t)
	// Install the immutable manager guard before invoking guest storage. The
	// fixture manager has no schedule/action workers, so this is not a live swap.
	original := m.ctx
	m.ctx = capacity.WithMonitor(context.Background(), storageCapacity{limited: true, minimum: 256})
	defer func() { m.ctx = original }()
	input, _ := json.Marshal(map[string]any{"name": "denied", "data": []byte("data")})
	if _, err := m.storageCall(ctx, call, "storage.write", input); !errors.Is(err, errStorage) {
		t.Fatal("request context bypassed manager capacity", err)
	}
}
