package store

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
)

// SnapshotFormat versions the logical database transport independently of releases.
const SnapshotFormat = 2

type DatabaseVersion struct {
	Format     int                `json:"format"`
	Driver     string             `json:"driver"`
	Schema     string             `json:"schema"`
	Migrations []MigrationVersion `json:"migrations"`
	Pending    int                `json:"pending_migrations"`
}
type MigrationVersion struct {
	Version  int    `json:"version"`
	Checksum string `json:"checksum"`
}
type snapshotRecord struct {
	Table   string          `json:"table,omitempty"`
	Columns []string        `json:"columns,omitempty"`
	Values  []snapshotValue `json:"values,omitempty"`
}
type snapshotValue struct {
	Type  string `json:"type"`
	Text  string `json:"text,omitempty"`
	Bytes []byte `json:"bytes,omitempty"`
}

// These complete operations use only host-defined identifiers. The order is the
// foreign-key dependency order, shared by export and transactional restore.
type snapshotTable struct{ name, columns string }

var snapshotTables = []snapshotTable{
	{"users", "id,username,password_hash,accent_color,terminal_font,terminal_font_size,created_at"},
	{"encryption_settings", "id,verification"},
	{"credentials", "id,name,public_key,fingerprint,algorithm,has_passphrase,encrypted_secret,created_at"},
	{"hosts", "id,name,address,port,username,credential_id,encrypted_password,run_as_sudo,encrypted_sudo_password,tags,version,created_at"},
	{"jobs", "id,name,script,execution_mode,stop_on_failure,version,created_at,run_as_sudo,schedule_cron,schedule_enabled,schedule_after,last_schedule_minute,notification_policy"},
	{"job_hosts", "job_id,host_id,position"},
	{"job_secrets", "job_id,name,encrypted_value"},
	{"runs", "run_sequence,id,job_id,job_name,script,execution_mode,stop_on_failure,status,started_at,finished_at,run_as_sudo,run_source,scheduled_at"},
	{"run_hosts", "run_id,host_id,name,address,port,position,status,message,exit_code,started_at,finished_at"},
	{"run_output", "id,run_id,host_id,data"},
	{"ssh_host_keys", "host_id,address,port,public_key"},
	{"notification_targets", "id,name,method,body,content_type,enabled,default_enabled,version,target_type,endpoint"},
	{"job_notification_targets", "job_id,target_id"},
	{"notification_secrets", "target_id,name,encrypted_value"},
	{"run_output_archives", "run_id,host_id,first_id,last_id,data"},
	{"job_host_tags", "job_id,tag"},
	{"job_host_exclusions", "job_id,host_id"},
	{"run_admissions", "user_id,request_id,run_id,job_id,job_version"},
	{"list_entries", "kind,id,owner_id,name_key,search_text,host_search"},
	{"list_tags", "kind,id,tag"},
	{"list_state", "version"},
	{"host_tags", "host_id,tag"},
	{"plugin_settings", "plugin_id,version"},
	{"plugin_connection_trust", "plugin_id,verification"},
	{"plugin_secrets", "plugin_id,name,encrypted_value"},
	{"plugin_schedules", "plugin_id,package_hash,action,owner_id,scopes,interval_minutes,enabled,next_run,version"},
	{"plugin_hosts", "plugin_id,source,remote_id,host_id"},
	{"plugin_action_reports", "plugin_id,action,target_id,owner_id,package_hash,version,attempt_id,runtime_id,state,started_at,finished_at,notification"},
	{"plugin_configurations", "id,plugin_id,name"},
	{"plugin_removed_defaults", "plugin_id"},
	{"api_keys", "id,user_id,name,token_hash,scopes,created_at,expires_at,purpose"},
}

// DatabaseVersion reports the validated applied migration history, not just the
// latest version number. Callers never infer compatibility from release names.
func (s *Store) DatabaseVersion(ctx context.Context) (DatabaseVersion, error) {
	return s.databaseVersion(ctx, migrations)
}

func (s *Store) databaseVersion(ctx context.Context, definitions fs.FS) (DatabaseVersion, error) {
	return s.databaseVersionAt(ctx, s.db, definitions)
}

func (s *Store) databaseVersionAt(ctx context.Context, conn migrationConnection, definitions fs.FS) (DatabaseVersion, error) {
	schema, err := schemaFingerprint(definitions)
	if err != nil {
		return DatabaseVersion{}, err
	}
	version := DatabaseVersion{Format: SnapshotFormat, Driver: s.db.dialect, Schema: schema}
	rows, err := conn.QueryContext(ctx, "SELECT version, checksum FROM schema_migrations ORDER BY version")
	if err != nil {
		return version, err
	}
	defer rows.Close()
	for rows.Next() {
		var migration MigrationVersion
		if err := rows.Scan(&migration.Version, &migration.Checksum); err != nil {
			return version, err
		}
		version.Migrations = append(version.Migrations, migration)
	}
	if err := rows.Err(); err != nil {
		return version, err
	}
	count, err := validateSnapshotVersion(version, definitions)
	if err != nil {
		return version, err
	}
	version.Pending = count - len(version.Migrations)
	return version, nil
}

// ExportSnapshot requires an offline ownership lease supplied by the CLI. One
// writer transaction freezes all rows until the complete logical stream is read.
func (s *Store) ExportSnapshot(ctx context.Context, output io.Writer, includeFiles func() error) error {
	owner, err := s.AcquireExecutionOwner(ctx)
	if err != nil {
		return err
	}
	defer owner.Close()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	encoder := json.NewEncoder(output)
	for _, table := range snapshotTables {
		// Write column names once per table, including empty tables. Older
		// backups can then omit newly added columns without reinterpreting IDs
		// or secrets as another field, and compressed histories avoid repeated
		// per-row schema metadata.
		if err := encoder.Encode(snapshotRecord{Table: table.name, Columns: strings.Split(table.columns, ",")}); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "SELECT "+table.columns+" FROM "+table.name)
		if err != nil {
			return err
		}
		if err := exportSnapshotRows(encoder, rows); err != nil {
			return err
		}
	}
	if includeFiles != nil {
		if err := includeFiles(); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// snapshotCursor preserves SQL cursor lifetime errors, including cancellation
// between advancing a row and decoding it.
type snapshotCursor interface {
	ColumnTypes() ([]*sql.ColumnType, error)
	Next() bool
	Scan(...any) error
	Err() error
	Close() error
}

func exportSnapshotRows(encoder *json.Encoder, rows snapshotCursor) error {
	defer rows.Close()
	columns, err := rows.ColumnTypes()
	if err != nil {
		return err
	}
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return err
		}
		record := snapshotRecord{Values: make([]snapshotValue, len(values))}
		for i, value := range values {
			cell := snapshotValue{Type: "null"}
			switch value := value.(type) {
			case nil:
			case int64:
				cell.Type = "integer"
				cell.Text = strconv.FormatInt(value, 10)
			case string:
				cell.Type = "text"
				cell.Text = value
			case []byte:
				kind := strings.ToUpper(columns[i].DatabaseTypeName())
				if strings.Contains(kind, "BLOB") || kind == "BYTEA" || strings.Contains(kind, "BINARY") {
					cell.Type = "bytes"
					cell.Bytes = value
				} else {
					cell.Type = "text"
					cell.Text = string(value)
				}
			default:
				return errors.New("unsupported database snapshot value")
			}
			record.Values[i] = cell
		}
		if err := encoder.Encode(record); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ImportSnapshot is CLI-only and refuses any populated target. Values are always
// parameters; archive table names only select entries from the fixed catalog.
func (s *Store) ImportSnapshot(ctx context.Context, input io.Reader, snapshotID string, publish func() error) error {
	if decoded, err := hex.DecodeString(snapshotID); err != nil || len(decoded) != 32 {
		return errors.New("invalid restore identity")
	}
	owner, err := s.AcquireExecutionOwner(ctx)
	if err != nil {
		return err
	}
	defer owner.Close()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range snapshotTables {
		if table.name == "list_state" {
			continue
		}
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table.name).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return errors.New("restore requires an empty database")
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM list_state"); err != nil {
		return err
	}
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	layout := snapshotLayout{}
	for scanner.Scan() {
		var record snapshotRecord
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&record); err != nil {
			return err
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return errors.New("snapshot rows must contain one JSON object")
		}
		table, header, err := layout.selectRecord(record)
		if err != nil {
			return err
		}
		if header {
			continue
		}
		if len(record.Values) != len(strings.Split(table.columns, ",")) {
			return errors.New("invalid snapshot row width")
		}
		args := make([]any, len(record.Values))
		for i, cell := range record.Values {
			switch cell.Type {
			case "null":
			case "integer":
				value, err := strconv.ParseInt(cell.Text, 10, 64)
				if err != nil {
					return err
				}
				args[i] = value
			case "text":
				args[i] = cell.Text
			case "bytes":
				args[i] = append([]byte{}, cell.Bytes...)
			default:
				return errors.New("invalid snapshot value type")
			}
		}
		override := ""
		if s.db.dialect == "postgres" && (table.name == "users" || table.name == "runs" || table.name == "run_output") {
			override = " OVERRIDING SYSTEM VALUE"
		}
		query := "INSERT INTO " + table.name + "(" + table.columns + ")" + override + " VALUES (" + placeholders(len(args)) + ")"
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("restore database row: %w", err)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	// Revoke transport sessions and internal keys when moving an installation.
	if _, err := tx.ExecContext(ctx, "DELETE FROM api_keys WHERE purpose = 'development'"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM list_entries WHERE kind = 'keys' AND id NOT IN (SELECT id FROM api_keys)"); err != nil {
		return err
	}
	if s.db.dialect == "postgres" {
		for _, table := range []struct{ name, column string }{{"users", "id"}, {"runs", "run_sequence"}, {"run_output", "id"}} {
			query := "SELECT setval(pg_get_serial_sequence('" + table.name + "', '" + table.column + "'), GREATEST(COALESCE(MAX(" + table.column + "), 0), 1), COUNT(*) > 0) FROM " + table.name
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO restore_state(id,snapshot_id) VALUES(1, ?)", snapshotID); err != nil {
		return err
	}
	if publish != nil {
		if err := publish(); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// ValidateSnapshotVersion accepts only this format and an exact known migration
// prefix. Unknown, reordered, pending and modified histories fail before import.
func ValidateSnapshotVersion(version DatabaseVersion) error {
	_, err := validateSnapshotVersion(version, migrations)
	return err
}

// Resolve compatibility and pending work from the same definition catalog.
func validateSnapshotVersion(version DatabaseVersion, definitions fs.FS) (int, error) {
	directory := "migrations/" + version.Driver
	if version.Driver == "mysql" || version.Driver == "mariadb" {
		directory = "migrations/mysql"
	}
	if decoded, err := hex.DecodeString(version.Schema); err != nil || len(decoded) != 32 {
		return 0, errors.New("invalid recovery schema fingerprint")
	}
	if (version.Format != 1 && version.Format != SnapshotFormat) || version.Pending != 0 || adapterFor(version.Driver) == nil || len(version.Schema) != 64 || len(version.Migrations) == 0 {
		return 0, errors.New("unsupported recovery database version")
	}
	entries, err := fs.ReadDir(definitions, directory)
	if err != nil {
		return 0, err
	}
	if len(version.Migrations) > len(entries) {
		return 0, errors.New("recovery database is newer than this executable")
	}
	for index, migration := range version.Migrations {
		body, err := fs.ReadFile(definitions, directory+"/"+entries[index].Name())
		if err != nil {
			return 0, err
		}
		if migration.Version != index+1 || migration.Checksum != fmt.Sprintf("%x", sha256.Sum256(body)) {
			return 0, errors.New("recovery migration history is unknown or damaged")
		}
	}
	return len(entries), nil
}

// RestoredSnapshot identifies a complete restore transaction, including after a
// lost COMMIT acknowledgement. A filesystem journal never assumes SQL success.
func (s *Store) RestoredSnapshot(ctx context.Context) (string, error) {
	return restoredSnapshot(ctx, s.db)
}
