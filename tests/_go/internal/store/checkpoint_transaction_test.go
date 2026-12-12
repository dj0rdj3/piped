package store

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestUpdateCheckpointDataImportIsAtomicAndRemainsRecoverableAfterRowFailure(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	original := compressedCheckpoint(t, db, ctx)
	documents := checkpointDocuments(t, original)
	usersReached := false
	for _, entry := range documents[0]["tables"].([]any) {
		table := entry.(map[string]any)
		if table["name"] == "users" {
			table["rows"] = 2
		}
	}
	for index, document := range documents {
		if document["table"] != "users" {
			continue
		}
		columns := document["columns"].([]any)
		originalValues := documents[index+1]["values"].([]any)
		second := make([]any, len(originalValues))
		copy(second, originalValues)
		for columnIndex, name := range columns {
			switch name {
			case "id":
				second[columnIndex] = map[string]any{"type": "integer", "text": "2"}
			case "username":
				second[columnIndex] = map[string]any{"type": "text", "text": "invalid-checkpoint-user"}
			case "password_hash":
				second[columnIndex] = map[string]any{"type": "null"}
				usersReached = true
			}
		}
		documents = append(append(append([]map[string]any{}, documents[:index+2]...), map[string]any{"values": second}), documents[index+2:]...)
		break
	}
	if !usersReached {
		t.Fatal("invalid row fixture did not reach its password constraint")
	}
	damaged := encodeCheckpointDocuments(t, documents)
	if _, err := ValidateUpdateSnapshot(ctx, bytes.NewReader(damaged)); err != nil {
		t.Fatal("row constraint fixture failed before SQL import", err)
	}
	err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(damaged))
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "null") {
		t.Fatal("invalid row did not reach the original NOT NULL constraint", err)
	}
	var users, ownership int
	if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&users); err != nil {
		t.Fatal(err)
	}
	if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM execution_ownership WHERE id = 1").Scan(&ownership); err != nil || ownership != 1 {
		t.Fatal("failed import committed a partial seed-state deletion", ownership, err)
	}
	expectedUsers := 1 // Transactional DDL retains the complete previous database.
	if db.db.dialect == "mysql" || db.db.dialect == "mariadb" {
		expectedUsers = 0 // DDL committed, but no partially imported row may commit.
	}
	if users != expectedUsers {
		t.Fatal("failed row import left an acknowledged partial database", users, expectedUsers)
	}
	if active, err := db.UpdateGuardActive(ctx); err != nil || !active {
		t.Fatal("failed restoration released its persistent write guard", active, err)
	}
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(original)); err != nil {
		t.Fatal("correct checkpoint could not resume after row import failure", err)
	}
	if err := ReleaseUpdateGuard(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if account, err := db.UserByName(context.Background(), "checkpoint-admin"); err != nil || account.PasswordHash != "original-password-hash" {
		t.Fatal("retry did not restore the original administrator", err)
	}
}
