package capacity

import (
	"context"
	"io"
)

// Writer checks the destination before each bounded allocation window. Keeping
// at most one MiB of credit avoids a statfs syscall for every tiny encoded frame.
type Writer struct {
	Context   context.Context
	Directory string
	Output    io.Writer
	credit    uint64
}

func (writer *Writer) Write(data []byte) (int, error) {
	if err := writer.Context.Err(); err != nil {
		return 0, err
	}
	if uint64(len(data)) > writer.credit {
		credit := max(uint64(len(data)), 1<<20)
		if err := RequireSpace(writer.Context, writer.Directory, credit); err != nil {
			return 0, err
		}
		writer.credit = credit
	}
	n, err := writer.Output.Write(data)
	if n > 0 {
		writer.credit -= uint64(n)
	}
	return n, err
}

// Reader leaves headroom for decoded rows, SQL pages and durable journal writes
// while importing. The SQL transaction and archive authentication remain owners
// of rollback; this reader cannot publish or acknowledge partially imported data.
type Reader struct {
	Context   context.Context
	Directory string
	Input     io.Reader
	credit    uint64
}

func (reader *Reader) Read(data []byte) (int, error) {
	if err := reader.Context.Err(); err != nil {
		return 0, err
	}
	if uint64(len(data)) > reader.credit {
		if err := RequireSpace(reader.Context, reader.Directory, 32<<20); err != nil {
			return 0, err
		}
		reader.credit = max(uint64(len(data)), 1<<20)
	}
	n, err := reader.Input.Read(data)
	if n > 0 {
		reader.credit -= uint64(n)
	}
	return n, err
}
