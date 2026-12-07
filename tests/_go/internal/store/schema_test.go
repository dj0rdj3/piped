package store

import (
	"testing"
	"testing/fstest"
)

func TestUpdateFingerprintDetectsEveryDatabaseMigrationChange(t *testing.T) {
	baseline := fstest.MapFS{
		"migrations/sqlite/001_fixture.sql":   {Data: []byte("CREATE TABLE sqlite_fixture (id INTEGER);")},
		"migrations/postgres/001_fixture.sql": {Data: []byte("CREATE TABLE postgres_fixture (id BIGINT);")},
		"migrations/mysql/001_fixture.sql":    {Data: []byte("CREATE TABLE mysql_fixture (id BIGINT) ENGINE=InnoDB;")},
	}
	fingerprint, err := schemaFingerprint(baseline)
	if err != nil || len(fingerprint) != 64 {
		t.Fatal(fingerprint, err)
	}
	for path, entry := range baseline {
		changed := fstest.MapFS{}
		for key, value := range baseline {
			changed[key] = value
		}
		changed[path] = &fstest.MapFile{Data: append(append([]byte{}, entry.Data...), []byte(" ALTER TABLE fixture ADD COLUMN changed TEXT;")...)}
		updated, err := schemaFingerprint(changed)
		if err != nil || updated == fingerprint {
			t.Fatal("migration change was invisible to updater", path, updated, err)
		}
		delete(changed, path)
		removed, err := schemaFingerprint(changed)
		if err != nil || removed == fingerprint {
			t.Fatal("removed migration was invisible", path, removed, err)
		}
	}
	if _, err := SchemaFingerprint(); err != nil {
		t.Fatal(err)
	}
	if _, err := schemaFingerprint(unreadableMigration{baseline}); err == nil {
		t.Fatal("unreadable migration accepted")
	}
	if _, err := schemaFingerprint(fstest.MapFS{}); err == nil {
		t.Fatal("missing migration directory accepted")
	}
	if _, err := schemaFingerprint(fstest.MapFS{"migrations/README.txt": {Data: []byte("no schema")}}); err == nil {
		t.Fatal("empty schema fingerprint accepted")
	}
}
