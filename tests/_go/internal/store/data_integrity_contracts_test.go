package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"

	"piped/internal/secrets"
)

func TestMissingNotificationMutationsCannotCreateOrDeleteOtherTargets(t *testing.T) {
	f := newAtomicFixture(t)
	ctx := context.Background()
	before := snapshotRows(t, f.db.db.DB)
	missing := f.target
	missing.ID = "missing-fixture"
	if _, err := f.db.SaveNotificationTarget(ctx, f.actor, missing, false, nil); !errors.Is(err, ErrNotFound) {
		t.Fatal("missing update accepted", err)
	}
	if err := f.db.DeleteNotificationTarget(ctx, f.actor, missing.ID, 1); !errors.Is(err, ErrNotFound) {
		t.Fatal("missing deletion accepted", err)
	}
	if !reflect.DeepEqual(before, snapshotRows(t, f.db.db.DB)) {
		t.Fatal("missing notification mutation affected existing records")
	}
}

func TestDamagedNotificationEndpointAndAmbiguousSecretsFailClosed(t *testing.T) {
	f := newAtomicFixture(t)
	ctx := context.Background()
	if _, err := f.db.db.ExecContext(ctx, "UPDATE notification_targets SET endpoint = 'invalid JSON' WHERE id = ?", f.target.ID); err != nil {
		t.Fatal(err)
	}
	items, err := f.db.NotificationTargets(ctx, f.actor)
	if err == nil || len(items) != 0 {
		t.Fatal("damaged notification endpoint released partial metadata", items, err)
	}
	previous := []NotificationSecret{{Name: "Token", Ciphertext: []byte("first")}, {Name: "TOKEN", Ciphertext: []byte("second")}}
	if values, err := resolveNotificationSecrets(previous, []NotificationSecret{{Name: "token"}}); !errors.Is(err, ErrNotificationSecret) || values != nil {
		t.Fatal("ambiguous ciphertext was silently rebound", values, err)
	}
	replacement := []byte("replacement")
	values, err := resolveNotificationSecrets(previous, []NotificationSecret{{Name: "Token", Ciphertext: replacement}})
	if err != nil || len(values) != 1 || values[0].Name != "Token" || !bytes.Equal(values[0].Ciphertext, replacement) {
		t.Fatal("explicit replacement could not recover ambiguous stored names", values, err)
	}
}

func TestVaultRejectsAuthenticatedButIncorrectVerificationPayload(t *testing.T) {
	f := newAtomicFixture(t)
	vault, err := secrets.New(bytes.Repeat([]byte{35}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec("INSERT INTO encryption_settings(id,verification) VALUES (1,?)", vault.Seal("vault-verification", []byte("incorrect marker"))); err != nil {
		t.Fatal(err)
	}
	if err := f.db.VerifyVault(context.Background(), vault); !errors.Is(err, secrets.ErrDecrypt) {
		t.Fatal("wrong authenticated vault marker was accepted", err)
	}
}

func TestListCursorWithoutPagingAndUnknownResourceCannotChangeIndex(t *testing.T) {
	f := newAtomicFixture(t)
	ctx := context.Background()
	before := snapshotRows(t, f.db.db.DB)
	if _, err := f.db.HostsPage(ctx, f.actor, ListRequest{Cursor: "unexpected-cursor"}); !errors.Is(err, ErrListRequest) {
		t.Fatal("unbounded cursor query accepted", err)
	}
	tx, err := f.db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := refreshListEntry(ctx, tx, "unknown-fixture", "host"); err == nil {
		t.Fatal("unknown index resource accepted")
	}
	tx.Rollback()
	if !reflect.DeepEqual(before, snapshotRows(t, f.db.db.DB)) {
		t.Fatal("invalid index request changed records")
	}
}

func TestBrokenListMetadataCannotReleasePartialResourcePage(t *testing.T) {
	f := newAtomicFixture(t)
	ctx := context.Background()
	if _, err := f.db.db.ExecContext(ctx, "UPDATE list_entries SET id = 'missing-host' WHERE kind = 'hosts' AND id = ?", f.host.ID); err != nil {
		t.Fatal(err)
	}
	before := snapshotRows(t, f.db.db.DB)
	if page, err := f.db.HostsPage(ctx, f.actor, ListRequest{Limit: 10}); err == nil || len(page.Items) != 0 {
		t.Fatal("inconsistent list returned successful partial page", page, err)
	}
	if !reflect.DeepEqual(before, snapshotRows(t, f.db.db.DB)) {
		t.Fatal("failed list read changed records")
	}
}

func TestMissingSavedHostFailsAndRollsBackOtherChanges(t *testing.T) {
	f := newAtomicFixture(t)
	ctx := context.Background()
	if _, err := f.db.db.ExecContext(ctx, `CREATE TRIGGER lose_host_after_insert AFTER INSERT ON hosts BEGIN DELETE FROM hosts WHERE id = NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	before := snapshotRows(t, f.db.db.DB)
	host := f.host
	host.ID = "new-host"
	host.Name = "New fixture host"
	host.Tags = nil
	if saved, err := f.db.SaveHost(ctx, f.actor, host, []byte("encrypted"), nil, true); !errors.Is(err, ErrNotFound) || saved.ID != "" {
		t.Fatal("missing saved host returned successful metadata", saved, err)
	}
	if !reflect.DeepEqual(before, snapshotRows(t, f.db.db.DB)) {
		t.Fatal("failed host save changed records")
	}
}

type incompleteHostSnapshot struct{ writeTransaction }

func (tx incompleteHostSnapshot) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	rows, err := tx.writeTransaction.QueryContext(ctx, query, args...)
	if err == nil && strings.Contains(query, "FROM hosts h LEFT JOIN credentials") {
		rows.Next()
	}
	return rows, err
}
func TestIncompleteConnectionSnapshotCannotCreateExecutionHistory(t *testing.T) {
	f := newAtomicFixture(t)
	ctx := context.Background()
	tx, err := f.db.beginAuthorized(ctx, f.actor, ScopeRunsWrite)
	if err != nil {
		t.Fatal(err)
	}
	run, connections, err := snapshotRun(ctx, incompleteHostSnapshot{tx}, "incomplete-run", f.job, "manual", 0)
	tx.Rollback()
	if !errors.Is(err, ErrJobHost) || run.ID != "" || connections != nil {
		t.Fatal("incomplete immutable connection set admitted", run.ID, connections, err)
	}
	runs, err := f.db.Runs(ctx, f.actor, f.job.ID)
	if err != nil || len(runs) != 0 {
		t.Fatal("incomplete snapshot created history", runs, err)
	}
}
