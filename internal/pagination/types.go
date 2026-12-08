// Package pagination defines public list requests and results independent of SQL.
package pagination

type ListRequest struct {
	Limit  int      `json:"limit,omitempty"` // Zero requests a complete read or explicit ID selection.
	Cursor string   `json:"cursor,omitempty"`
	Query  string   `json:"q,omitempty"`
	Tag    string   `json:"tag,omitempty"`
	IDs    []string `json:"ids,omitempty"`
}

type ListInfo struct {
	Total      int    `json:"total"`
	Matched    int    `json:"matched"`
	NextCursor string `json:"next_cursor"`
}

type Page[T any] struct {
	Items []T
	Info  ListInfo
	Tags  []string
}
