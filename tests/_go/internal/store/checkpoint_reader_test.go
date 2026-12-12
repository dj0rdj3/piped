package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func checkpointDocuments(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	compressed, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer compressed.Close()
	decoder := json.NewDecoder(compressed)
	documents := []map[string]any{}
	for {
		var document map[string]any
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			return documents
		}
		if err != nil {
			t.Fatal(err)
		}
		documents = append(documents, document)
	}
}

func encodeCheckpointDocuments(t *testing.T, documents []map[string]any) []byte {
	t.Helper()
	var output bytes.Buffer
	compressed := gzip.NewWriter(&output)
	encoder := json.NewEncoder(compressed)
	for _, document := range documents {
		if err := encoder.Encode(document); err != nil {
			t.Fatal(err)
		}
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestUpdateCheckpointReaderRejectsInvalidInventoryRowsAndVersions(t *testing.T) {
	db, _, ctx := checkpointFixture(t)
	snapshot := compressedCheckpoint(t, db, ctx)
	for _, scenario := range []string{"format", "pending migrations", "unknown field", "migration checksum", "unknown table", "duplicate table", "missing columns", "negative count", "wrong row count", "excess rows", "unknown sequence", "negative sequence", "duplicate sequence", "unknown sequence column", "missing table header", "duplicate table header", "wrong column name", "invalid column identifier", "duplicate column", "mixed row header", "unknown row field", "unknown value", "overflow integer", "row before header", "short row", "missing rows", "missing required table"} {
		t.Run(scenario, func(t *testing.T) {
			documents := checkpointDocuments(t, snapshot)
			header := documents[0]
			tables := header["tables"].([]any)
			firstTable := tables[0].(map[string]any)
			sequence := header["sequences"].([]any)[0].(map[string]any)
			switch scenario {
			case "format":
				header["format"] = 99
			case "pending migrations":
				header["database"].(map[string]any)["pending_migrations"] = 1
			case "unknown field":
				header["execute_sql"] = "DROP TABLE users"
			case "migration checksum":
				header["database"].(map[string]any)["migrations"].([]any)[0].(map[string]any)["checksum"] = strings.Repeat("0", 64)
			case "unknown table":
				firstTable["name"] = "unrelated_table"
			case "duplicate table":
				header["tables"] = append(tables, firstTable)
			case "missing columns":
				firstTable["columns"] = []any{}
			case "negative count":
				firstTable["rows"] = -1
			case "wrong row count":
				firstTable["rows"] = firstTable["rows"].(float64) + 1
			case "excess rows":
				if firstTable["rows"].(float64) == 0 {
					t.Fatal("row bound fixture has no migration history")
				}
				firstTable["rows"] = 0
			case "unknown sequence":
				sequence["table"] = "unrelated_table"
			case "negative sequence":
				sequence["value"] = -1
			case "duplicate sequence":
				header["sequences"] = append(header["sequences"].([]any), sequence)
			case "unknown sequence column":
				sequence["column"] = "unrelated_column"
			case "missing table header":
				documents = append(documents[:1], documents[2:]...)
			case "duplicate table header":
				documents = append(append(append([]map[string]any{}, documents[:2]...), documents[1]), documents[2:]...)
			case "wrong column name":
				documents[1]["columns"].([]any)[0] = "column; DROP TABLE users"
			case "invalid column identifier", "duplicate column":
				columns := firstTable["columns"].([]any)
				changed := any("column; DROP TABLE users")
				if scenario == "duplicate column" {
					if len(columns) < 2 {
						t.Fatal("duplicate column fixture needs two history columns")
					}
					changed = columns[1]
				}
				columns[0], documents[1]["columns"].([]any)[0] = changed, changed
			case "mixed row header":
				documents[1]["values"] = []any{}
			case "unknown row field":
				documents[2]["execute_sql"] = "DROP TABLE users"
			case "unknown value", "overflow integer":
				cell := documents[2]["values"].([]any)[0].(map[string]any)
				if scenario == "unknown value" {
					cell["type"] = "sql_expression"
				} else {
					cell["type"] = "integer"
					cell["text"] = "9223372036854775808"
				}
			case "row before header":
				documents[1], documents[2] = documents[2], documents[1]
			case "short row":
				documents[2]["values"] = []any{}
			case "missing rows":
				documents = append(documents[:2], documents[3:]...)
			case "missing required table":
				retained := []any{}
				removed := false
				for _, value := range tables {
					table := value.(map[string]any)
					if table["name"] == "encryption_settings" {
						if table["rows"].(float64) != 0 {
							t.Fatal("required-table fixture unexpectedly contains a vault marker")
						}
						removed = true
						continue
					}
					retained = append(retained, value)
				}
				if !removed {
					t.Fatal("required-table fixture was not captured")
				}
				header["tables"] = retained
				filtered := []map[string]any{}
				for _, document := range documents {
					if document["table"] != "encryption_settings" {
						filtered = append(filtered, document)
					}
				}
				documents = filtered
			}
			if _, err := readCheckpointSnapshot(ctx, bytes.NewReader(encodeCheckpointDocuments(t, documents)), nil); err == nil {
				t.Fatal("invalid checkpoint accepted", scenario)
			}
		})
	}
}

func TestUpdateCheckpointReaderPreservesValuesAndPropagatesReadFailures(t *testing.T) {
	db, _, ctx := checkpointFixture(t)
	snapshot := compressedCheckpoint(t, db, ctx)
	rows := 0
	passwordFound := false
	if _, err := readCheckpointSnapshot(ctx, bytes.NewReader(snapshot), func(row checkpointRow) error {
		rows++
		for _, value := range row.values {
			passwordFound = passwordFound || value == "original-password-hash"
		}
		return nil
	}); err != nil || rows < 1 || !passwordFound {
		t.Fatal("valid checkpoint lost its row values", rows, passwordFound, err)
	}
	failure := errors.New("checkpoint fixture read failure")
	if _, err := readCheckpointSnapshot(ctx, bytes.NewReader(snapshot), func(checkpointRow) error { return failure }); !errors.Is(err, failure) {
		t.Fatal("row import failure was ignored", err)
	}
	if _, err := readCheckpointSnapshot(ctx, checkpointSeekFailure{failure}, nil); !errors.Is(err, failure) {
		t.Fatal("snapshot rewind failure was ignored", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := readCheckpointSnapshot(cancelled, bytes.NewReader(snapshot), nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled checkpoint validation continued", err)
	}
	var empty bytes.Buffer
	compressed := gzip.NewWriter(&empty)
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readCheckpointSnapshot(ctx, bytes.NewReader(empty.Bytes()), nil); err == nil {
		t.Fatal("empty checkpoint accepted")
	}
	if err := decodeCheckpointRecord([]byte(`{} {}`), new(checkpointSnapshotHeader)); err == nil {
		t.Fatal("multiple header objects accepted")
	}
}

type checkpointSeekFailure struct{ err error }

func (input checkpointSeekFailure) Read([]byte) (int, error)       { return 0, input.err }
func (input checkpointSeekFailure) Seek(int64, int) (int64, error) { return 0, input.err }
