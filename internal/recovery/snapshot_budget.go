package recovery

import "io"

// The nested database gzip stream needs its own decoded-byte budget: the outer
// tar member limit bounds compressed bytes and cannot bound gzip expansion.
type snapshotBudgetReader struct {
	input     io.Reader
	remaining int64
}

func (reader *snapshotBudgetReader) Read(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	limit := min(int64(len(data)), reader.remaining+1)
	n, err := reader.input.Read(data[:limit])
	if int64(n) > reader.remaining {
		return 0, ErrArchive
	}
	reader.remaining -= int64(n)
	return n, err
}

type snapshotBudgetWriter struct {
	output    io.Writer
	remaining int64
}

func (writer *snapshotBudgetWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > writer.remaining {
		return 0, ErrArchive
	}
	n, err := writer.output.Write(data)
	writer.remaining -= int64(n)
	return n, err
}
