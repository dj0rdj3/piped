package store

import (
	"context"
	"testing"
)

func TestTinyOutputPacketsHaveBoundedHistoryMetadataWithoutDiscardingBytes(t *testing.T) {
	db, actor := archiveFixture(t)
	ctx := context.Background()
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// Model many short durable prompt writes in one fixture transaction, without
	// issuing thousands of filesystem syncs during a boundary-only regression.
	for range 4097 {
		if _, err := tx.ExecContext(ctx, "INSERT INTO run_output(run_id,host_id,data) VALUES ('archive','host',?)", []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	page, more, err := db.RunOutputTail(ctx, actor, "archive", "host")
	if err != nil || !more || len(page) != 4096 {
		t.Fatal("tiny chunks escaped the bounded history metadata budget", len(page), more, err)
	}
	older, more, err := db.RunOutputBefore(ctx, actor, "archive", "host", page[0].ID, 0)
	if err != nil || more || len(older) != 1 || string(older[0].Data) != "x" || older[0].ID >= page[0].ID {
		t.Fatal("bounded metadata discarded retained history", older, more, err)
	}
}
