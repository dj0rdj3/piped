package update

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestContainerCallersRefuseUnrecoverableVolumeIdentities(t *testing.T) {
	for _, scenario := range []string{"prepare app", "prepare companion", "companion configuration", "replace app"} {
		t.Run(scenario, func(t *testing.T) {
			d, engine := companionFixture(t)
			current := Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
			release := Release{Version: "v1.0.1"}
			invalid := containerMount{Type: "volume", Destination: "/var/lib/piped", RW: true}
			var operationErr error
			switch scenario {
			case "prepare app":
				app := engine.containers[oldContainerID]
				app.Mounts = append(app.Mounts, invalid)
				engine.containers[oldContainerID] = app
				operationErr = d.Prepare(preparedFixtureContext(t, context.Background(), d, release.Version), release, current)
			case "prepare companion":
				helper := engine.containers[helperOldID]
				helper.Mounts = append(helper.Mounts, invalid)
				engine.containers[helperOldID] = helper
				operationErr = d.prepareCompanion(context.Background(), release, current)
			case "companion configuration":
				helper := engine.containers[helperOldID]
				helper.Mounts = append(helper.Mounts, invalid)
				_, operationErr = companionConfig(helper, imageID, []string{"updater"}, strings.Repeat("1", 32), false)
			case "replace app":
				d.options.Companion = ""
				if err := d.Prepare(preparedFixtureContext(t, context.Background(), d, release.Version), release, current); err != nil {
					t.Fatal(err)
				}
				if err := d.Stop(context.Background()); err != nil {
					t.Fatal(err)
				}
				if err := d.Backup(context.Background()); err != nil {
					t.Fatal(err)
				}
				d.old.Mounts = append(d.old.Mounts, invalid)
				operationErr = d.Replace(context.Background())
			}
			if operationErr == nil || !strings.Contains(operationErr.Error(), "persistent identity") {
				t.Fatal("container lifecycle ignored an unrecoverable allocated volume", operationErr)
			}
			if _, found := engine.current(newContainerID); found {
				t.Fatal("invalid volume state created a replacement application")
			}
			app, found := engine.current(oldContainerID)
			if !found || app.Image != composeOldImage {
				t.Fatal("invalid volume state discarded the retained source application")
			}
			if scenario == "replace app" {
				if err := d.Rollback(context.Background()); err != nil {
					t.Fatal("refused replacement could not restore the retained application", err)
				}
				app, found = engine.current("piped")
				if !found || app.ID != oldContainerID || !app.State.Running || engine.checkpoint.Phase != "rolled_back" {
					t.Fatal("refused replacement did not restore source readiness and checkpoint direction")
				}
			} else if !app.State.Running {
				t.Fatal("failed preparation stopped the source application")
			}
			if scenario == "prepare app" {
				if _, err := os.Stat(d.pending); !os.IsNotExist(err) {
					t.Fatal("invalid preparation published replacement authority", err)
				}
			}
		})
	}
}

func TestCompanionRecoveryValidatesTheDatabaseCheckpointBeforeItsOwnJournal(t *testing.T) {
	d, _ := companionFixture(t)
	d.journal.Checkpoint = &containerCheckpoint{}
	if err := d.validateCompanionRecovery(); err == nil {
		t.Fatal("companion recovery accepted an invalid database transition")
	}
}
