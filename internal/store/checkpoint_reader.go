package store

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
)

type checkpointRow struct {
	table  snapshotTable
	values []any
}

// ValidateUpdateSnapshot checks the complete bounded logical stream without
// opening or changing a destination database.
func ValidateUpdateSnapshot(ctx context.Context, input io.ReadSeeker) (DatabaseVersion, error) {
	header, err := readCheckpointSnapshot(ctx, input, nil)
	return header.Database, err
}

// Validate the entire compressed snapshot before any DDL, then rewind the same
// authenticated private file for restoration. Memory is bounded by one row.
func readCheckpointSnapshot(ctx context.Context, input io.ReadSeeker, row func(checkpointRow) error) (checkpointSnapshotHeader, error) {
	var header checkpointSnapshotHeader
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return header, err
	}
	compressed, err := gzip.NewReader(input)
	if err != nil {
		return header, err
	}
	defer compressed.Close()
	limited := &io.LimitedReader{R: compressed, N: (1 << 40) + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	if !scanner.Scan() {
		return header, errors.Join(errors.New("missing update checkpoint header"), scanner.Err())
	}
	if err := decodeCheckpointRecord(scanner.Bytes(), &header); err != nil {
		return header, err
	}
	if header.Format != 1 || header.Database.Pending != 0 {
		return header, errors.New("unsupported update checkpoint format")
	}
	if err := ValidateSnapshotVersion(header.Database); err != nil {
		return header, err
	}
	definitions := checkpointMigrationFiles{FS: migrations, directory: migrationDirectory(header.Database.Driver), count: len(header.Database.Migrations)}
	allowed, err := checkpointTableNames(definitions, header.Database.Driver)
	if err != nil {
		return header, err
	}
	expected := make(map[string]checkpointTable, len(header.Tables))
	for _, table := range header.Tables {
		if !slices.Contains(allowed, table.Name) || table.Name == "update_guard" || expected[table.Name].Name != "" || table.Rows < 0 || len(table.Columns) == 0 || len(table.Columns) > 256 {
			return header, errors.New("invalid update checkpoint table inventory")
		}
		expected[table.Name] = table
	}
	seenSequences := make(map[string]bool)
	for _, sequence := range header.Sequences {
		key := sequence.Table + "." + sequence.Column
		validColumn := sequence.Column == "" && header.Database.Driver == "sqlite" || checkpointIdentifier.MatchString(sequence.Column) && slices.Contains(expected[sequence.Table].Columns, sequence.Column) && header.Database.Driver != "sqlite"
		if expected[sequence.Table].Name == "" || !validColumn || seenSequences[key] || sequence.Value < 0 || header.Database.Driver != "sqlite" && sequence.Value == 0 || header.Database.Driver != "postgres" && sequence.Called {
			return header, errors.New("invalid update checkpoint sequence")
		}
		seenSequences[key] = true
	}
	seen := make(map[string]bool)
	counts := make(map[string]int64)
	var current snapshotTable
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return header, err
		}
		var record snapshotRecord
		if err := decodeCheckpointRecord(scanner.Bytes(), &record); err != nil {
			return header, err
		}
		if record.Table != "" {
			if expected[record.Table].Name == "" || !slices.Equal(expected[record.Table].Columns, record.Columns) || seen[record.Table] || record.Values != nil {
				return header, errors.New("invalid update checkpoint table header")
			}
			columns := make(map[string]bool, len(record.Columns))
			for _, column := range record.Columns {
				if !checkpointIdentifier.MatchString(column) || columns[column] {
					return header, errors.New("invalid update checkpoint column")
				}
				columns[column] = true
			}
			current = snapshotTable{name: record.Table, columns: strings.Join(record.Columns, ",")}
			seen[record.Table] = true
			continue
		}
		if current.name == "" || record.Columns != nil || record.Values == nil || len(record.Values) != len(strings.Split(current.columns, ",")) {
			return header, errors.New("invalid update checkpoint row")
		}
		values := make([]any, len(record.Values))
		counts[current.name]++
		if counts[current.name] > expected[current.name].Rows {
			return header, errors.New("update checkpoint row count mismatch")
		}
		for index, value := range record.Values {
			switch value.Type {
			case "null":
			case "integer":
				integer, err := strconv.ParseInt(value.Text, 10, 64)
				if err != nil {
					return header, err
				}
				values[index] = integer
			case "text":
				values[index] = value.Text
			case "bytes":
				values[index] = append([]byte{}, value.Bytes...)
			default:
				return header, errors.New("invalid update checkpoint value")
			}
		}
		if row != nil {
			if err := row(checkpointRow{table: current, values: values}); err != nil {
				return header, err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return header, err
	}
	if limited.N == 0 || !seen["schema_migrations"] || !seen["users"] || !seen["encryption_settings"] {
		return header, errors.New("incomplete or oversized update checkpoint")
	}
	for name, table := range expected {
		if !seen[name] || counts[name] != table.Rows {
			return header, errors.New("update checkpoint table or rows are missing")
		}
	}
	return header, nil
}

func decodeCheckpointRecord(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("update checkpoint records require one JSON object")
	}
	return nil
}
