package store

import (
	"errors"
	"slices"
	"strings"
)

// Format 1 rows use the frozen beta7 positional layout. Format 2 introduces
// named table headers and value-only rows. Never mix the two encodings or infer
// historical column positions from the current application's schema.
type snapshotLayout struct {
	current snapshotTable
	seen    map[string]bool
	legacy  bool
}

func (layout *snapshotLayout) selectRecord(record snapshotRecord) (snapshotTable, bool, error) {
	if record.Columns != nil {
		if layout.legacy || record.Values != nil || record.Table == "" {
			return snapshotTable{}, false, errors.New("invalid snapshot table header")
		}
		if layout.seen[record.Table] {
			return snapshotTable{}, false, errors.New("duplicate snapshot table header")
		}
		table, err := selectSnapshotColumns(record.Table, record.Columns)
		if err != nil {
			return snapshotTable{}, false, err
		}
		if layout.seen == nil {
			layout.seen = make(map[string]bool)
		}
		layout.seen[record.Table] = true
		layout.current = table
		return table, true, nil
	}
	if layout.seen != nil {
		if record.Table != "" || record.Values == nil {
			return snapshotTable{}, false, errors.New("snapshot values must follow their table header")
		}
		return layout.current, false, nil
	}
	columns, ok := legacySnapshotColumns[record.Table]
	if !ok {
		return snapshotTable{}, false, errors.New("unknown legacy snapshot table")
	}
	table, err := selectSnapshotColumns(record.Table, strings.Split(columns, ","))
	if err != nil {
		return snapshotTable{}, false, err
	}
	layout.legacy = true
	return table, false, nil
}

func selectSnapshotColumns(name string, columns []string) (snapshotTable, error) {
	tableIndex := slices.IndexFunc(snapshotTables, func(table snapshotTable) bool { return table.name == name })
	if tableIndex < 0 {
		return snapshotTable{}, errors.New("unknown snapshot table")
	}
	allowed := strings.Split(snapshotTables[tableIndex].columns, ",")
	if len(columns) == 0 || len(columns) > len(allowed) {
		return snapshotTable{}, errors.New("invalid snapshot column count")
	}
	seen := make(map[string]bool, len(columns))
	selected := make([]string, len(columns))
	for position, column := range columns {
		columnIndex := slices.Index(allowed, column)
		if columnIndex < 0 || seen[column] {
			return snapshotTable{}, errors.New("unknown or duplicate snapshot column")
		}
		seen[column] = true
		selected[position] = allowed[columnIndex]
	}
	// Only exact host-defined identifiers reach SQL. Values remain parameters.
	return snapshotTable{name: snapshotTables[tableIndex].name, columns: strings.Join(selected, ",")}, nil
}
