package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestComposeSubsequentUpdatesReplaceAndRecoverAnExistingManagedPin(t *testing.T) {
	// A UI replacement inherits the original file labels; a later Compose up
	// adds the automatic override to them. Both must allow the next UI update.
	for _, reconciled := range []bool{false, true} {
		for _, rollback := range []bool{false, true} {
			name := "before-compose-up"
			if reconciled {
				name = "after-compose-up"
			}
			if rollback {
				name += "/rollback"
			} else {
				name += "/success"
			}
			t.Run(name, func(t *testing.T) {
				d, engine := composeDeploymentFixture(t)
				pinPath := filepath.Join(d.composeDirectory, "compose.override.yaml")
				previous := composeDocumentFixture("homelab", composeOldDigest)
				if err := os.WriteFile(pinPath, previous, 0600); err != nil {
					t.Fatal(err)
				}
				if reconciled {
					var labels map[string]string
					if err := json.Unmarshal(engine.old.Config["Labels"], &labels); err != nil {
						t.Fatal(err)
					}
					labels["com.docker.compose.project.config_files"] += "," + pinPath
					engine.old.Config["Labels"] = json.RawMessage(encodeFixture(t, labels))
				}
				prepareComposeFixture(t, d)
				var recorded dockerJournal
				data, err := os.ReadFile(d.pending)
				if err != nil || json.Unmarshal(data, &recorded) != nil || recorded.Compose == nil {
					t.Fatal("subsequent update lacks durable recovery intent", err)
				}
				if !bytes.Equal(recorded.Compose.Before, previous) || !bytes.Equal(recorded.Compose.Rollback, previous) {
					t.Fatal("subsequent update lost the previously selected image")
				}
				ctx := context.Background()
				if err := d.Stop(ctx); err != nil {
					t.Fatal(err)
				}
				if err := d.Replace(ctx); err != nil {
					t.Fatal(err)
				}
				if err := d.Start(ctx); err != nil {
					t.Fatal(err)
				}
				expected := composeDocumentFixture("homelab", composeNewDigest)
				if rollback {
					if err := d.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					expected = previous
					if engine.created || !engine.old.State.Running || engine.deleted {
						t.Fatal("subsequent update failed to restore the previous container")
					}
				} else if err := d.Healthy(ctx, "v1.0.1"); err != nil || !engine.deleted {
					t.Fatal("subsequent update did not commit the healthy container", err)
				}
				actual, err := os.ReadFile(pinPath)
				if err != nil || !bytes.Equal(actual, expected) {
					t.Fatal("subsequent update retained the wrong desired image", err)
				}
				if _, err := os.Stat(d.pending); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("completed subsequent update retained an active journal", err)
				}
				entries, err := os.ReadDir(d.composeDirectory)
				if err != nil || len(entries) != 2 {
					t.Fatal("updates accumulated extra manifests or temporary files", err)
				}
			})
		}
	}
}
