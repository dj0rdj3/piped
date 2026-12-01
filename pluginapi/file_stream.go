package pluginapi

import (
	"errors"
	"io"
)

const fileChunkBytes = 1024 * 1024

var errFileStream = errors.New("plugin file stream is closed or operation failed")

// FileReader streams a private plugin file without loading it all into memory.
// Handles are local to this action and are closed automatically when it exits.
type FileReader struct {
	handle uint32
	size   int64
}

func OpenFile(name string) (*FileReader, error) {
	var result struct {
		Handle uint32 `json:"handle"`
		Size   int64  `json:"size"`
	}
	if err := Call("storage.open-read", struct {
		Name string `json:"name"`
	}{name}, &result); err != nil {
		return nil, err
	}
	return &FileReader{handle: result.Handle, size: result.Size}, nil
}

func (f *FileReader) Size() int64 { return f.size }

func (f *FileReader) Read(p []byte) (int, error) {
	if f.handle == 0 {
		return 0, errFileStream
	}
	if len(p) == 0 {
		return 0, nil
	}
	if len(p) > fileChunkBytes {
		p = p[:fileChunkBytes]
	}
	count := fileIO(1, f.handle, p)
	if count < 0 || int(count) > len(p) {
		return 0, errFileStream
	}
	if count == 0 {
		return 0, io.EOF
	}
	return int(count), nil
}

// WriteTo keeps io.Copy transfers bounded even when the destination has a
// ReaderFrom fast path with a different buffer size.
func (f *FileReader) WriteTo(destination io.Writer) (int64, error) {
	return copyFileStream(destination, f)
}

func (f *FileReader) Close() error {
	if f.handle == 0 {
		return nil
	}
	handle := f.handle
	f.handle = 0
	return Call("storage.close-read", struct {
		Handle uint32 `json:"handle"`
	}{handle}, nil)
}

// FileWriter stages an atomic replacement. Commit publishes it; Close discards
// uncommitted data. A failed write cannot be committed. The limit is 1 GiB.
type FileWriter struct {
	handle uint32
	failed bool
}

func CreateFile(name string) (*FileWriter, error) {
	var result struct {
		Handle uint32 `json:"handle"`
	}
	if err := Call("storage.open-write", struct {
		Name string `json:"name"`
	}{name}, &result); err != nil {
		return nil, err
	}
	return &FileWriter{handle: result.Handle}, nil
}

func (f *FileWriter) Write(p []byte) (int, error) {
	if f.handle == 0 || f.failed {
		return 0, errFileStream
	}
	written := 0
	for len(p) > 0 {
		chunk := p[:min(len(p), fileChunkBytes)]
		count := fileIO(2, f.handle, chunk)
		if count < 0 || int(count) != len(chunk) {
			f.failed = true
			return written, errFileStream
		}
		written += int(count)
		p = p[count:]
	}
	return written, nil
}

func (f *FileWriter) ReadFrom(source io.Reader) (int64, error) {
	return copyFileStream(f, source)
}

func (f *FileWriter) Commit() error {
	if f.handle == 0 || f.failed {
		return errFileStream
	}
	handle := f.handle
	// A commit error can follow a successful rename. Never automatically retry it.
	f.handle = 0
	return Call("storage.commit-write", struct {
		Handle uint32 `json:"handle"`
	}{handle}, nil)
}

func (f *FileWriter) Close() error {
	if f.handle == 0 {
		return nil
	}
	handle := f.handle
	f.handle = 0
	return Call("storage.abort-write", struct {
		Handle uint32 `json:"handle"`
	}{handle}, nil)
}

// WriteFileFrom uses a fixed-size buffer and publishes only a complete copy.
func WriteFileFrom(name string, source io.Reader) error {
	file, err := CreateFile(name)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := copyFileStream(file, source); err != nil {
		return err
	}
	return file.Commit()
}

// ReadFileTo streams a file into a destination with a fixed-size buffer.
func ReadFileTo(name string, destination io.Writer) error {
	file, err := OpenFile(name)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = copyFileStream(destination, file)
	return err
}

// Hide optional WriterTo/ReaderFrom fast paths so the SDK controls chunk size.
func copyFileStream(destination io.Writer, source io.Reader) (int64, error) {
	return io.CopyBuffer(struct{ io.Writer }{destination}, struct{ io.Reader }{source}, make([]byte, fileChunkBytes))
}
