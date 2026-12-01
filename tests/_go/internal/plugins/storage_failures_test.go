package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"piped/internal/store"
)

func TestInterruptedStorageCommitPreservesTheLastCommittedFile(t *testing.T) {
	for _, fault := range []string{"closed descriptor", "cancelled operation", "missing staging file", "quota changed"} {
		t.Run(fault, func(t *testing.T) {
			manager, call, ctx, module := streamFixture(t)
			root := call.entry.storage
			if err := root.WriteFile("state", []byte("last committed value"), 0600); err != nil {
				t.Fatal(err)
			}
			handle := streamControl(t, manager, call, ctx, "storage.open-write", map[string]string{"name": "state"})
			if !module.Memory().Write(0, []byte("replacement")) || manager.fileIO(ctx, module, 2, handle, 0, 11) != 11 {
				t.Fatal("positive staging write failed")
			}
			stream := call.streams[handle]
			temporary := stream.temporary
			switch fault {
			case "closed descriptor":
				if err := stream.file.Close(); err != nil {
					t.Fatal(err)
				}
			case "cancelled operation":
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			case "missing staging file":
				if err := root.Remove(temporary); err != nil {
					t.Fatal(err)
				}
			case "quota changed":
				file, err := root.OpenFile("quota", os.O_CREATE|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				if err := file.Truncate(1024 * 1024 * 1024); err != nil {
					file.Close()
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			}
			input, _ := json.Marshal(map[string]uint32{"handle": handle})
			if _, err := manager.storageCall(ctx, call, "storage.commit-write", input); err == nil {
				t.Fatal("interrupted replacement reported success")
			}
			// A cancelled host call leaves cleanup to invocation teardown, which must
			// also erase its transfer buffer and retire the staging capability.
			call.closeStreams()
			value, err := root.ReadFile("state")
			if err != nil || string(value) != "last committed value" {
				t.Fatal("failed replacement changed committed data", err)
			}
			if len(call.streams) != 0 || call.staging != nil {
				t.Fatal("failed replacement retained a live file capability")
			}
			if _, err := root.Lstat(temporary); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed replacement left a staging file", err)
			}
			if !bytes.Equal(call.fileBuffer, make([]byte, len(call.fileBuffer))) {
				t.Fatal("failed invocation retained transferred bytes")
			}
		})
	}
}

func TestUnavailableStorageCannotBeUsedThroughRetainedInvocationHandles(t *testing.T) {
	manager, call, ctx, _ := streamFixture(t)
	root := call.entry.storage
	if err := root.WriteFile("state", []byte("committed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"storage.list", "storage.read", "storage.write", "storage.delete", "storage.open-read", "storage.open-write"} {
		input := json.RawMessage(`{"name":"state"}`)
		if method == "storage.list" {
			input = json.RawMessage(`{}`)
		}
		if _, err := manager.storageCall(ctx, call, method, input); err == nil {
			t.Fatalf("retained root accepted %s after close", method)
		}
	}
	if err := syncDirectory(root); err == nil {
		t.Fatal("closed root reported a durable sync")
	}
	if file, _, err := temporaryFile(root); err == nil || file != nil {
		if file != nil {
			file.Close()
		}
		t.Fatal("closed root created a temporary file")
	}
}

func TestStorageRechecksCancellationAfterAuthorizationBeforeDiskAccess(t *testing.T) {
	manager, call, ctx, _ := streamFixture(t)
	if err := call.entry.storage.WriteFile("state", []byte("committed"), 0600); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	manager.config.Authorize = func(context.Context, store.Actor, string) error { cancel(); return nil }
	if _, err := manager.storageCall(cancelled, call, "storage.delete", json.RawMessage(`{"name":"state"}`)); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled storage mutation was accepted", err)
	}
	value, err := call.entry.storage.ReadFile("state")
	if err != nil || string(value) != "committed" {
		t.Fatal("cancellation after authorization deleted committed data", err)
	}
}
