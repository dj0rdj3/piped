package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"strings"
	"testing"
)

func compressedCheckpoint(t *testing.T, db *Store, ctx context.Context) []byte {
	t.Helper()
	var output bytes.Buffer
	compressed := gzip.NewWriter(&output)
	if err := db.ExportUpdateSnapshot(ctx, compressed, nil); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestUpdateCheckpointRestoreRefusesUnavailableDestinationBeforeInitialization(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	snapshot := compressedCheckpoint(t, db, ctx)
	if settings.Driver == "sqlite" {
		settings.Path += ".missing"
	} else {
		settings.DSN = "%invalid"
	}
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); err == nil {
		t.Fatal("restore acknowledged an unavailable destination")
	}
	if active, err := db.UpdateGuardActive(ctx); err != nil || !active {
		t.Fatal("failed destination validation released the source guard", active, err)
	}
}

func TestUpdateCheckpointRejectsInvalidReferencesBeforeCommittingRestoredRows(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	user, err := db.UserByName(ctx, "checkpoint-admin")
	if err != nil {
		t.Fatal(err)
	}
	actor := actorFor(t, db, user, "checkpoint-reference-session")
	host, err := db.SaveHost(ctx, actor, Host{ID: "reference-host", Name: "Original host", Address: "example.com", Port: 22, Username: "fixture"}, []byte("original encrypted password"), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	original := compressedCheckpoint(t, db, ctx)
	documents := checkpointDocuments(t, original)
	reached := false
	for index, document := range documents {
		if document["table"] != "hosts" {
			continue
		}
		for column, name := range document["columns"].([]any) {
			if name == "credential_id" {
				documents[index+1]["values"].([]any)[column] = map[string]any{"type": "text", "text": "missing-credential"}
				reached = true
			} else if name == "encrypted_password" {
				// Keep the independent credential-or-password constraint valid
				// so this fixture reaches foreign-key validation specifically.
				documents[index+1]["values"].([]any)[column] = map[string]any{"type": "null"}
			}
		}
		break
	}
	if !reached {
		t.Fatal("foreign-key fixture did not reach the credential reference")
	}
	damaged := encodeCheckpointDocuments(t, documents)
	if _, err := ValidateUpdateSnapshot(ctx, bytes.NewReader(damaged)); err != nil {
		t.Fatal("foreign-key fixture failed before database reference validation", err)
	}
	operationErr := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(damaged))
	if operationErr == nil || db.db.dialect == "sqlite" && !strings.Contains(operationErr.Error(), "violates database references") {
		t.Fatal("restore committed an invalid credential reference", operationErr)
	}
	if active, err := db.UpdateGuardActive(ctx); err != nil || !active {
		t.Fatal("invalid restored references opened ordinary writes", active, err)
	}
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(original)); err != nil {
		t.Fatal("invalid reference prevented a correct retry", err)
	}
	if err := ReleaseUpdateGuard(ctx, settings); err != nil {
		t.Fatal(err)
	}
	actual, err := db.Hosts(context.Background(), actor)
	if err != nil || len(actual) != 1 || actual[0].ID != host.ID || actual[0].Name != "Original host" || actual[0].CredentialID != "" {
		t.Fatal("corrected retry lost the original host or retained the invalid reference", actual, err)
	}
}

func TestUpdateCheckpointRestoresSchemaSessionsAndDeletedIdentityHighWatermark(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	if _, err := db.db.ExecContext(ctx, "INSERT INTO users(id,username,password_hash,created_at) VALUES(500,'deleted-checkpoint-user','hash',1)"); err != nil {
		t.Fatal(err)
	}
	if db.db.dialect == "postgres" {
		if _, err := db.db.ExecContext(ctx, "SELECT setval(pg_get_serial_sequence('users','id'),500,true)"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.db.ExecContext(ctx, "DELETE FROM users WHERE id = 500"); err != nil {
		t.Fatal(err)
	}
	snapshot := compressedCheckpoint(t, db, ctx)
	if _, err := db.db.ExecContext(ctx, "ALTER TABLE users ADD COLUMN candidate_only VARCHAR(40) NOT NULL DEFAULT 'candidate'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, "UPDATE users SET password_hash = 'candidate-password'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, "DELETE FROM sessions"); err != nil {
		t.Fatal(err)
	}
	for attempt := range 2 {
		if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); err != nil {
			t.Fatalf("rollback attempt %d: %v", attempt, err)
		}
		var hash string
		if err := db.db.QueryRowContext(ctx, "SELECT password_hash FROM users WHERE username = 'checkpoint-admin'").Scan(&hash); err != nil || hash != "original-password-hash" {
			t.Fatal("rollback did not restore original credentials", hash, err)
		}
		var sessions int
		if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions WHERE token_hash = 'synthetic-checkpoint-session'").Scan(&sessions); err != nil || sessions != 1 {
			t.Fatal("rollback lost the original authenticated session", sessions, err)
		}
		if _, err := db.db.ExecContext(ctx, "SELECT candidate_only FROM users"); err == nil {
			t.Fatal("rollback kept a candidate schema column")
		}
		if _, err := db.InitAdmin(context.Background(), "blocked-after-restore", "hash"); !errors.Is(err, ErrUpdateInProgress) {
			t.Fatal("rollback opened writes before the old version was committed", err)
		}
	}
	if err := ReleaseUpdateGuard(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(context.Background(), "INSERT INTO users(username,password_hash,created_at) VALUES('next-user','hash',1)"); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.db.QueryRowContext(context.Background(), "SELECT id FROM users WHERE username = 'next-user'").Scan(&id); err != nil || id != 501 {
		t.Fatal("rollback reused a deleted identity or lost its high watermark", id, err)
	}
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); err == nil {
		t.Fatal("completed upgrade could restore a stale checkpoint over later writes", err)
	}
	var count int
	if err := db.db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM users WHERE username = 'next-user'").Scan(&count); err != nil || count != 1 {
		t.Fatal("refused stale rollback changed committed data", count, err)
	}
}

func TestUpdateCheckpointRefusesUnrelatedReferencesBeforeBackupAndRestore(t *testing.T) {
	for _, beforeBackup := range []bool{true, false} {
		t.Run(map[bool]string{true: "before backup", false: "before restore"}[beforeBackup], func(t *testing.T) {
			db, settings, ctx := checkpointFixture(t)
			var snapshot []byte
			if !beforeBackup {
				snapshot = compressedCheckpoint(t, db, ctx)
			}
			if _, err := db.db.ExecContext(ctx, "CREATE TABLE unrelated_checkpoint_reference (user_id BIGINT NOT NULL, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE)"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.db.ExecContext(ctx, "INSERT INTO unrelated_checkpoint_reference(user_id) SELECT id FROM users"); err != nil {
				t.Fatal(err)
			}
			var err error
			if beforeBackup {
				err = db.ExportUpdateSnapshot(ctx, &bytes.Buffer{}, nil)
			} else {
				err = RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot))
			}
			if err == nil || !strings.Contains(err.Error(), "unrelated tables") {
				t.Fatal("unrelated cascading reference was not refused", err)
			}
			var count int
			if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM unrelated_checkpoint_reference").Scan(&count); err != nil || count != 1 {
				t.Fatal("checkpoint damaged unrelated data", count, err)
			}
		})
	}
}

func TestUpdateCheckpointRejectsMalformedSourceBeforePublishingGuard(t *testing.T) {
	db, _, ctx := checkpointFixture(t)
	if _, err := db.db.ExecContext(ctx, "ALTER TABLE users ADD COLUMN unsupported_source VARCHAR(40)"); err != nil {
		t.Fatal(err)
	}
	if err := db.ExportUpdateSnapshot(ctx, &bytes.Buffer{}, nil); err == nil || !strings.Contains(err.Error(), "original application columns") {
		t.Fatal("unreconstructable source schema was acknowledged", err)
	}
	if err := db.migrate(context.Background()); err != nil {
		t.Fatal("refused checkpoint retained its guard", err)
	}
}

func TestUpdateCheckpointRejectsCorruptionAndWrongDatabaseBeforeDDL(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	snapshot := compressedCheckpoint(t, db, ctx)
	for _, damaged := range [][]byte{nil, []byte("not a database archive"), snapshot[:len(snapshot)-8]} {
		if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(damaged)); err == nil {
			t.Fatal("damaged checkpoint was restored")
		}
	}
	settings.Driver = map[string]string{"sqlite": "postgres", "postgres": "mysql", "mysql": "sqlite", "mariadb": "sqlite"}[db.db.dialect]
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); err == nil || !strings.Contains(err.Error(), "different database family") {
		t.Fatal("checkpoint was accepted for another database", err)
	}
	var users int
	if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&users); err != nil || users != 1 {
		t.Fatal("invalid checkpoint changed live data", users, err)
	}
}

func TestUpdateCheckpointCannotExportOrRestoreWhileExecutionIsOwned(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	snapshot := compressedCheckpoint(t, db, ctx)
	owner, err := db.AcquireExecutionOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := db.ExportUpdateSnapshot(ctx, &bytes.Buffer{}, nil); !errors.Is(err, ErrExecutionOwned) {
		t.Fatal("checkpoint could run while execution workers still owned the database", err)
	}
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); !errors.Is(err, ErrExecutionOwned) {
		t.Fatal("restore could replace a database still owned by execution workers", err)
	}
	account, err := db.UserByName(ctx, "checkpoint-admin")
	if err != nil || account.PasswordHash != "original-password-hash" {
		t.Fatal("refused maintenance changed original credentials", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if settings.Driver == "sqlite" {
		settings.Driver = "" // The documented default also applies to recovery.
	}
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); err != nil {
		t.Fatal("maintenance remained blocked after workers released execution", err)
	}
}

func TestUpdateCheckpointRejectsMissingIdentityInventoryAndPreservesDeletedIDs(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	if _, err := db.db.ExecContext(ctx, "INSERT INTO users(id,username,password_hash,created_at) VALUES(500,'deleted-identity-fixture','hash',1)"); err != nil {
		t.Fatal(err)
	}
	if db.db.dialect == "postgres" {
		if _, err := db.db.ExecContext(ctx, "SELECT setval(pg_get_serial_sequence('users','id'),500,true)"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.db.ExecContext(ctx, "DELETE FROM users WHERE id = 500"); err != nil {
		t.Fatal(err)
	}
	snapshot := compressedCheckpoint(t, db, ctx)
	documents := checkpointDocuments(t, snapshot)
	sequences := documents[0]["sequences"].([]any)
	retained := []any{}
	removed := false
	for _, value := range sequences {
		if value.(map[string]any)["table"] == "users" {
			removed = true
		} else {
			retained = append(retained, value)
		}
	}
	if !removed {
		t.Fatal("identity fixture did not include the deleted user high watermark")
	}
	documents[0]["sequences"] = retained
	damaged := encodeCheckpointDocuments(t, documents)
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(damaged)); err == nil {
		t.Fatal("restore accepted an archive missing an identity high watermark")
	}
	if _, err := db.InitAdmin(context.Background(), "blocked-incomplete-restore", "hash"); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatal("incomplete identity inventory released the recovery fence", err)
	}
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); err != nil {
		t.Fatal("complete checkpoint could not retry after rejected identity inventory", err)
	}
	if err := ReleaseUpdateGuard(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(context.Background(), "INSERT INTO users(username,password_hash,created_at) VALUES('next-identity-fixture','hash',1)"); err != nil {
		t.Fatal(err)
	}
	account, err := db.UserByName(context.Background(), "next-identity-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if account.ID != 501 {
		t.Fatal("checkpoint recovery reused an acknowledged deleted identity", account.ID)
	}
}

func TestUpdateCheckpointRefusesIncompleteOriginalTableDefinitions(t *testing.T) {
	for _, scenario := range []string{"missing table", "different columns"} {
		t.Run(scenario, func(t *testing.T) {
			db, settings, ctx := checkpointFixture(t)
			snapshot := compressedCheckpoint(t, db, ctx)
			documents := checkpointDocuments(t, snapshot)
			inventory := []any{}
			found := false
			for _, value := range documents[0]["tables"].([]any) {
				table := value.(map[string]any)
				if table["name"] == "plugin_hosts" {
					if table["rows"].(float64) != 0 {
						t.Fatal("table completeness fixture unexpectedly contains plugin links")
					}
					found = true
					if scenario == "missing table" {
						continue
					}
					table["columns"].([]any)[0] = "unsupported_column"
				}
				inventory = append(inventory, value)
			}
			if !found {
				t.Fatal("checkpoint omitted the application table used by this fixture")
			}
			documents[0]["tables"] = inventory
			retained := []map[string]any{}
			for _, document := range documents {
				if document["table"] == "plugin_hosts" {
					if scenario == "missing table" {
						continue
					}
					document["columns"].([]any)[0] = "unsupported_column"
				}
				retained = append(retained, document)
			}
			if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(encodeCheckpointDocuments(t, retained))); err == nil {
				t.Fatal("restore accepted an incomplete or altered application schema")
			}
			if _, err := db.InitAdmin(context.Background(), "blocked-incomplete-schema", "hash"); !errors.Is(err, ErrUpdateInProgress) {
				t.Fatal("rejected schema inventory released the write fence", err)
			}
			if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); err != nil {
				t.Fatal("complete schema could not be recovered after an invalid attempt", err)
			}
			account, err := db.UserByName(ctx, "checkpoint-admin")
			if err != nil || account.PasswordHash != "original-password-hash" {
				t.Fatal("recovery lost the original credentials", err)
			}
		})
	}
}

func TestUpdateCheckpointRejectsIdentityAssignedToANonIdentityTable(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	snapshot := compressedCheckpoint(t, db, ctx)
	documents := checkpointDocuments(t, snapshot)
	changed := false
	for _, value := range documents[0]["sequences"].([]any) {
		sequence := value.(map[string]any)
		if sequence["table"] == "users" {
			sequence["table"] = "hosts"
			changed = true
		}
	}
	if !changed {
		t.Fatal("identity fixture did not include the original user counter")
	}
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(encodeCheckpointDocuments(t, documents))); err == nil {
		t.Fatal("restore assigned a user identity counter to a non-identity host table")
	}
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); err != nil {
		t.Fatal("complete identity inventory could not retry after rejection", err)
	}
	account, err := db.UserByName(ctx, "checkpoint-admin")
	if err != nil || account.PasswordHash != "original-password-hash" {
		t.Fatal("invalid identity assignment damaged the original account", err)
	}
}
