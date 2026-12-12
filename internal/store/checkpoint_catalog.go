package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

var checkpointIdentifier = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,127}$`)
var checkpointCreateTable = regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z_][a-z0-9_]*)\s*\(`)
var checkpointCreateTableStart = regexp.MustCompile(`(?i)\bCREATE\s+TABLE\b`)

func migrationDirectory(dialect string) string {
	if dialect == "mysql" || dialect == "mariadb" {
		return "migrations/mysql"
	}
	return "migrations/" + dialect
}

func checkpointTableNames(definitions fs.FS, dialect string) ([]string, error) {
	directory := migrationDirectory(dialect)
	entries, err := fs.ReadDir(definitions, directory)
	if err != nil {
		return nil, err
	}
	names := []string{"schema_migrations"}
	for _, entry := range entries {
		body, err := fs.ReadFile(definitions, directory+"/"+entry.Name())
		if err != nil {
			return nil, err
		}
		matches := checkpointCreateTable.FindAllStringSubmatch(string(body), -1)
		if len(matches) != len(checkpointCreateTableStart.FindAll(body, -1)) {
			return nil, errors.New("unsupported update checkpoint table definition")
		}
		for _, match := range matches {
			name := match[1]
			if !checkpointIdentifier.MatchString(name) {
				return nil, errors.New("unsupported update checkpoint table identifier")
			}
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	if len(names) > 1024 {
		return nil, errors.New("update checkpoint table limit exceeded")
	}
	return names, nil
}

func (s *Store) checkpointTables(ctx context.Context, conn migrationConnection, definitions fs.FS) ([]snapshotTable, error) {
	names, err := checkpointTableNames(definitions, s.db.dialect)
	if err != nil {
		return nil, err
	}
	query := "SELECT name, type FROM sqlite_schema WHERE type IN ('table', 'view')"
	if s.db.dialect == "postgres" {
		query = "SELECT table_name, table_type FROM information_schema.tables WHERE table_schema = current_schema()"
	} else if s.db.dialect != "sqlite" {
		query = "SELECT table_name, table_type FROM information_schema.tables WHERE table_schema = DATABASE()"
	}
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	found := make(map[string]bool)
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		if slices.Contains(names, name) && name != "update_guard" {
			if kind != "table" && kind != "BASE TABLE" {
				return nil, errors.Join(errors.New("update checkpoint requires application tables"), rows.Close())
			}
			found[name] = true
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	tables := make([]snapshotTable, 0, len(found))
	for _, name := range names {
		if !found[name] {
			continue
		}
		columns, err := s.checkpointTableColumns(ctx, conn, name)
		if err != nil {
			return nil, err
		}
		if len(columns) == 0 || len(columns) > 256 {
			return nil, errors.New("unsupported update checkpoint column count")
		}
		for _, column := range columns {
			if !checkpointIdentifier.MatchString(column) {
				return nil, errors.New("unsupported update checkpoint column identifier")
			}
		}
		tables = append(tables, snapshotTable{name: name, columns: strings.Join(columns, ",")})
	}
	return tables, nil
}

func (s *Store) checkpointTableColumns(ctx context.Context, conn migrationConnection, name string) ([]string, error) {
	query := "SELECT name FROM pragma_table_info(?) ORDER BY cid"
	if s.db.dialect == "postgres" {
		query = "SELECT column_name FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = ? AND is_generated = 'NEVER' ORDER BY ordinal_position"
	} else if s.db.dialect != "sqlite" {
		query = "SELECT column_name FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND COALESCE(generation_expression, '') = '' ORDER BY ordinal_position"
	}
	// Catalog queries keep a stable result type across DDL. Cached SELECT *
	// descriptions can refer to the candidate's now-replaced table layout.
	rows, err := conn.QueryContext(ctx, s.db.query(query), name)
	if err != nil {
		return nil, err
	}
	columns := []string{}
	if s.db.dialect == "sqlite" && name == "runs" {
		columns = append(columns, "rowid")
	}
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		columns = append(columns, column)
	}
	return columns, errors.Join(rows.Err(), rows.Close())
}

// Refuse manually changed application tables before creating a checkpoint that
// the immutable schema could not reconstruct. Column order varies by dialect.
func (s *Store) validateCheckpointSource(tables []snapshotTable) error {
	expected := append([]snapshotTable{}, snapshotTables...)
	expected = append(expected, snapshotTable{"schema_migrations", "version,checksum"}, snapshotTable{"sessions", "token_hash,user_id,created_at,expires_at"}, snapshotTable{"execution_ownership", "id,token"}, snapshotTable{"restore_state", "id,snapshot_id"}, snapshotTable{"store_lock", "id"})
	if s.db.dialect == "sqlite" {
		expected = slices.DeleteFunc(expected, func(table snapshotTable) bool { return table.name == "store_lock" })
	}
	if len(tables) != len(expected) {
		return errors.New("update checkpoint requires every original application table")
	}
	for _, table := range tables {
		index := slices.IndexFunc(expected, func(candidate snapshotTable) bool { return candidate.name == table.name })
		if index < 0 {
			return errors.New("update checkpoint contains an unsupported application table")
		}
		actual := strings.Split(table.columns, ",")
		columns := strings.Split(s.db.query(expected[index].columns), ",")
		slices.Sort(actual)
		slices.Sort(columns)
		if !slices.Equal(actual, columns) {
			return fmt.Errorf("update checkpoint requires the original application columns for %s", table.name)
		}
	}
	return nil
}

// Every caller has already selected an embedded migration table or validated a
// database column with checkpointIdentifier. Archive strings never become SQL.
func (s *Store) checkpointQuote(identifier string) string {
	if s.db.dialect == "mysql" || s.db.dialect == "mariadb" {
		return "`" + identifier + "`"
	}
	return `"` + identifier + `"`
}
