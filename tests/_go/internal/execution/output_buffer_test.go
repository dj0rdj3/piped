package execution

import (
	"bytes"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

type batchRecorder struct {
	mu    sync.Mutex
	data  bytes.Buffer
	calls int
	fail  error
	short bool
}

func (w *batchRecorder) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	if w.fail != nil {
		return 0, w.fail
	}
	if w.short {
		return 0, nil
	}
	return w.data.Write(data)
}
func TestOutputBatchingPreservesEveryByteAndFlushesBeforeCompletion(t *testing.T) {
	target := &batchRecorder{}
	writer := newOutputBuffer(target)
	plain := bytes.Repeat([]byte("masked output\n"), 10000)
	for start := 0; start < len(plain); start += 31 {
		end := min(len(plain), start+31)
		if n, err := writer.Write(plain[start:end]); err != nil || n != end-start {
			t.Fatal(n, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(target.data.Bytes(), plain) || target.calls > 100 {
		t.Fatal("bytes lost or tiny writes not coalesced", target.calls)
	}
	if err := writer.Close(); err != nil {
		t.Fatal("close not idempotent", err)
	}
	if _, err := writer.Write([]byte("late")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("write after finalization accepted", err)
	}
}
func TestOutputBatchingFlushesQuietPromptsAndPropagatesStorageFailure(t *testing.T) {
	target := &batchRecorder{}
	writer := newOutputBuffer(target)
	defer writer.Close()
	if _, err := writer.Write([]byte("Password: ")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		target.mu.Lock()
		n := target.data.Len()
		target.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("quiet prompt was not flushed")
		}
		time.Sleep(time.Millisecond)
	}
	failure := errors.New("durable output failed")
	for _, fixture := range []*batchRecorder{{fail: failure}, {short: true}} {
		buffered := newOutputBuffer(fixture)
		_, err := buffered.Write(bytes.Repeat([]byte{'x'}, 65536))
		expected := failure
		if fixture.short {
			expected = io.ErrShortWrite
		}
		if !errors.Is(err, expected) || !errors.Is(buffered.Close(), expected) {
			t.Fatal("failed persistence acknowledged as success", err)
		}
		if _, err := buffered.Write([]byte("late")); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal(err)
		}
	}
}
