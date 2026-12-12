package store

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

func TestCheckpointCatalogRefusesUnreadableAndOversizedMigrationDefinitions(t *testing.T) {
	for _, scenario := range []string{"missing directory", "unreadable file", "too many tables"} {
		t.Run(scenario, func(t *testing.T) {
			files := fstest.MapFS{}
			if scenario == "unreadable file" {
				files["migrations/sqlite/001.sql"] = &fstest.MapFile{Mode: fs.ModeDir}
			} else if scenario == "too many tables" {
				var sql strings.Builder
				for index := 0; index < 1025; index++ {
					fmt.Fprintf(&sql, "CREATE TABLE table_%d (id INTEGER);\n", index)
				}
				files["migrations/sqlite/001.sql"] = &fstest.MapFile{Data: []byte(sql.String())}
			}
			if names, err := checkpointTableNames(files, "sqlite"); err == nil || names != nil {
				t.Fatal("unreadable or excessive schema was acknowledged as a complete catalog", names, err)
			}
		})
	}
}

func TestCheckpointCatalogRejectsIncompleteOrUnsafeDatabaseMetadata(t *testing.T) {
	for _, scenario := range []string{"definitions", "inventory query", "inventory scan", "inventory iteration", "inventory close", "view", "column query", "empty columns", "unsafe column"} {
		t.Run(scenario, func(t *testing.T) {
			reached := false
			p := &protocolFixture{}
			p.failure = func(query string) error {
				if scenario == "inventory query" && strings.Contains(query, "sqlite_schema") || scenario == "column query" && strings.Contains(query, "pragma_table_info") {
					reached = true
					return errInjectedStorage
				}
				return nil
			}
			p.response = func(query string) []driver.Value {
				if strings.Contains(query, "sqlite_schema") {
					if scenario == "inventory scan" {
						reached = true
						return []driver.Value{"users"}
					}
					if scenario == "view" {
						reached = true
						return []driver.Value{"users", "view"}
					}
					return []driver.Value{"users", "table"}
				}
				if scenario == "empty columns" {
					reached = true
					return nil
				}
				if scenario == "unsafe column" {
					reached = true
					return []driver.Value{`id"; DROP TABLE users;--`}
				}
				return []driver.Value{"id"}
			}
			p.rowFailure = func(query string, next bool) error {
				if strings.Contains(query, "sqlite_schema") && (scenario == "inventory iteration" && next || scenario == "inventory close" && !next) {
					reached = true
					return errInjectedStorage
				}
				return nil
			}
			db := protocolStore(t, "sqlite", p)
			var definitions fs.FS = migrations
			if scenario == "definitions" {
				definitions, reached = fstest.MapFS{}, true
			}
			tables, err := db.checkpointTables(context.Background(), db.db.DB, definitions)
			if !reached || err == nil || tables != nil {
				t.Fatal("invalid database metadata was acknowledged as a complete checkpoint catalog", reached, tables, err)
			}
		})
	}
}

func TestCheckpointSourceRequiresOnlyTheOriginalApplicationInventory(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	tables, err := db.checkpointTables(ctx, db.db.DB, migrations)
	if err != nil || db.validateCheckpointSource(tables) != nil {
		t.Fatal("unaltered application catalog did not pass its control", err)
	}
	for _, scenario := range []string{"missing table", "renamed table", "renamed column"} {
		t.Run(scenario, func(t *testing.T) {
			changed := append([]snapshotTable(nil), tables...)
			if scenario == "missing table" {
				changed = changed[1:]
			} else if scenario == "renamed table" {
				changed[0].name = "operator_table"
			} else {
				changed[0].columns += ",operator_column"
			}
			if err := db.validateCheckpointSource(changed); err == nil {
				t.Fatal("checkpoint silently accepted a changed application schema")
			}
		})
	}
}
