package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"math/rand"
	"testing"
)

type unavailableOutputSource struct{ calls int }

func (s *unavailableOutputSource) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	s.calls++
	return nil, errors.New("fixture output unavailable")
}

func TestOutputReaderCancellationAndStorageFailureCannotReturnBufferedData(t *testing.T) {
	source := &unavailableOutputSource{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader := outputReader{source: source, ctx: ctx, chunks: []OutputChunk{{ID: 1, Data: []byte("private")}}}
	if more, err := reader.hasMore(); more || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled reader disclosed availability", more, err)
	}
	if chunk, err := reader.next(); chunk.ID != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled reader disclosed output", err)
	}
	if source.calls != 0 {
		t.Fatal("cancelled reader accessed storage")
	}
	reader = outputReader{source: source, ctx: context.Background()}
	if more, err := reader.hasMore(); more || err == nil {
		t.Fatal("storage failure reported empty successful page", more, err)
	}
	if source.calls != 1 {
		t.Fatal("storage failure was retried", source.calls)
	}
}

func TestOutputArchiveRejectsInvalidChunkCountAndTruncatedPayload(t *testing.T) {
	for _, chunks := range [][]OutputChunk{nil, make([]OutputChunk, 65)} {
		if data, err := encodeOutputBlock(chunks); err == nil || data != nil {
			t.Fatal("invalid block count encoded", len(chunks), err)
		}
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	var frame [12]byte
	binary.BigEndian.PutUint64(frame[:8], 1)
	binary.BigEndian.PutUint32(frame[8:], 4)
	if _, err := writer.Write(frame[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if chunks, err := decodeOutputBlock(compressed.Bytes(), 1, 1); err == nil || chunks != nil {
		t.Fatal("truncated framed payload accepted", chunks, err)
	}
}

type archiveWriterFailure struct {
	bytes.Buffer
	at, calls int
}

func (w *archiveWriterFailure) Write(data []byte) (int, error) {
	w.calls++
	if w.calls == w.at {
		return 0, io.ErrClosedPipe
	}
	return w.Buffer.Write(data)
}

func TestOutputArchiveWriterPropagatesEveryCompressedWriteFailure(t *testing.T) {
	chunks := make([]OutputChunk, 64)
	random := rand.New(rand.NewSource(41))
	var expected bytes.Buffer
	for i := range chunks {
		data := make([]byte, 4096)
		if _, err := random.Read(data); err != nil {
			t.Fatal(err)
		}
		chunks[i] = OutputChunk{ID: int64(i + 1), Data: data}
		var header [12]byte
		binary.BigEndian.PutUint64(header[:8], uint64(i+1))
		binary.BigEndian.PutUint32(header[8:], 4096)
		expected.Write(header[:])
		expected.Write(data)
	}
	baseline := &archiveWriterFailure{}
	if err := writeOutputBlock(baseline, chunks); err != nil {
		t.Fatal("valid archive failed", err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(baseline.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, expected.Bytes()) {
		t.Fatal("archive framing changed IDs or binary output")
	}
	for at := 1; at <= baseline.calls; at++ {
		writer := &archiveWriterFailure{at: at}
		if err := writeOutputBlock(writer, chunks); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal("compressed writer failure was swallowed", at, err)
		}
	}
}

func TestOutputPageCannotHideFailureCheckingForAnotherPage(t *testing.T) {
	source := &unavailableOutputSource{}
	chunks := make([]OutputChunk, 64)
	for i := range chunks {
		chunks[i] = OutputChunk{ID: int64(64 - i), Data: make([]byte, 4096)}
	}
	reader := &outputReader{source: source, ctx: context.Background(), chunks: chunks, descending: true}
	page, more, err := outputPage(reader, 0, 0)
	if err == nil || page != nil || more || source.calls != 1 {
		t.Fatal("full page hid failure reading continuation", len(page), more, source.calls, err)
	}
}
