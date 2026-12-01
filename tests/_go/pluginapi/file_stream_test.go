//go:build !wasip1 || !wasm

package pluginapi

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestNativeSDKCannotAccessHostCapabilities(t *testing.T) {
	for _, operation := range []struct {
		name string
		call func(t *testing.T) error
	}{
		{"secret", func(t *testing.T) error {
			value, err := ReadSecret("TOKEN")
			if value != nil {
				t.Fatal("secret returned without a WASI host")
			}
			return err
		}},
		{"list", func(t *testing.T) error {
			value, err := ListFiles()
			if value != nil {
				t.Fatal("files returned without a WASI host")
			}
			return err
		}},
		{"read", func(t *testing.T) error {
			value, err := ReadFile("state")
			if value != nil {
				t.Fatal("file contents returned without a WASI host")
			}
			return err
		}},
		{"write", func(t *testing.T) error { return WriteFile("state", []byte("private")) }},
		{"delete", func(t *testing.T) error { return DeleteFile("state") }},
		{"stream write", func(t *testing.T) error { return WriteFileFrom("state", strings.NewReader("private")) }},
		{"stream read", func(t *testing.T) error { return ReadFileTo("state", io.Discard) }},
	} {
		t.Run(operation.name, func(t *testing.T) {
			if err := operation.call(t); err == nil || !strings.Contains(err.Error(), "WASI runtime") {
				t.Fatalf("host capability did not fail closed: %v", err)
			}
		})
	}
}

func TestFileStreamsRejectClosedOrFailedHandles(t *testing.T) {
	reader := &FileReader{size: 123}
	if reader.Size() != 123 {
		t.Fatal("reported file size changed")
	}
	if n, err := reader.Read(make([]byte, 1)); n != 0 || !errors.Is(err, errFileStream) {
		t.Fatal("closed reader accepted I/O")
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	reader.handle = 1
	if n, err := reader.Read(nil); n != 0 || err != nil {
		t.Fatal("empty read changed the stream")
	}
	if n, err := reader.Read(make([]byte, fileChunkBytes+1)); n != 0 || !errors.Is(err, errFileStream) {
		t.Fatal("host read failure not reported")
	}
	if err := reader.Close(); err == nil {
		t.Fatal("host close failure was hidden")
	}
	if err := reader.Close(); err != nil {
		t.Fatal("reader close was retried")
	}
	writer := &FileWriter{}
	if _, err := writer.Write([]byte("x")); !errors.Is(err, errFileStream) {
		t.Fatal("closed writer accepted data")
	}
	if err := writer.Commit(); !errors.Is(err, errFileStream) {
		t.Fatal("closed writer committed")
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	writer.handle = 1
	if n, err := writer.Write(nil); n != 0 || err != nil {
		t.Fatal("empty write failed")
	}
	if n, err := writer.Write([]byte("x")); n != 0 || !errors.Is(err, errFileStream) {
		t.Fatal("host write failure not reported")
	}
	if err := writer.Commit(); !errors.Is(err, errFileStream) {
		t.Fatal("failed write could commit")
	}
	if err := writer.Close(); err == nil {
		t.Fatal("abort failure hidden")
	}
	if err := writer.Close(); err != nil {
		t.Fatal("writer abort retried")
	}
	writer = &FileWriter{handle: 1}
	if err := writer.Commit(); err == nil {
		t.Fatal("host commit failure hidden")
	}
	if err := writer.Commit(); !errors.Is(err, errFileStream) {
		t.Fatal("uncertain commit retried")
	}
}

type boundedReader struct {
	remaining int
	maximum   int
}

func (r *boundedReader) Read(p []byte) (int, error) {
	if len(p) > r.maximum {
		return 0, errors.New("copy requested an unbounded buffer")
	}
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.remaining)
	for i := range p[:n] {
		p[i] = 'x'
	}
	r.remaining -= n
	return n, nil
}
func (*boundedReader) WriteTo(io.Writer) (int64, error) {
	return 0, errors.New("unbounded WriterTo fast path used")
}

type boundedWriter struct{ bytes.Buffer }

func (*boundedWriter) ReadFrom(io.Reader) (int64, error) {
	return 0, errors.New("unbounded ReaderFrom fast path used")
}

func TestStreamCopyBoundsTransfersAndPropagatesIOFailures(t *testing.T) {
	const size = 2*1024*1024 + 17
	source := &boundedReader{remaining: size, maximum: 1024 * 1024}
	destination := &boundedWriter{}
	n, err := copyFileStream(destination, source)
	if err != nil || n != size || destination.Len() != int(n) {
		t.Fatalf("bounded copy: %d %v", n, err)
	}
	if !bytes.Equal(destination.Bytes(), bytes.Repeat([]byte{'x'}, int(n))) {
		t.Fatal("copy corrupted file contents")
	}
	reader := &FileReader{}
	if _, err := reader.WriteTo(io.Discard); !errors.Is(err, errFileStream) {
		t.Fatal("reader fast path lost stream error")
	}
	writer := &FileWriter{}
	if _, err := writer.ReadFrom(strings.NewReader("x")); !errors.Is(err, errFileStream) {
		t.Fatal("writer fast path lost stream error")
	}
}
