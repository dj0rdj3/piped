package execution

import (
	"io"
	"sync"
	"time"
)

// outputBuffer coalesces already-masked bytes before durable SQL writes. Readers
// only see committed output. Close joins the timer and flushes before a host can
// finalize, including cancellation and shutdown. Memory is bounded to 64 KiB.
type outputBuffer struct {
	mu     sync.Mutex
	target io.Writer
	data   []byte
	err    error
	closed bool
	stop   chan struct{}
	done   chan struct{}
}

func newOutputBuffer(target io.Writer) *outputBuffer {
	writer := &outputBuffer{data: make([]byte, 0, 64*1024), target: target, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(writer.done)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-writer.stop:
				return
			case <-ticker.C:
				writer.mu.Lock()
				writer.flush()
				writer.mu.Unlock()
			}
		}
	}()
	return writer
}

func (w *outputBuffer) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, io.ErrClosedPipe
	}
	written := 0
	for len(data) > 0 && w.err == nil {
		size := min(len(data), 64*1024-len(w.data))
		w.data = append(w.data, data[:size]...)
		data = data[size:]
		written += size
		if len(w.data) == 64*1024 {
			w.flush()
		}
	}
	return written, w.err
}

func (w *outputBuffer) flush() {
	if len(w.data) == 0 || w.err != nil {
		return
	}
	var written int
	written, w.err = w.target.Write(w.data)
	if w.err == nil && written != len(w.data) {
		w.err = io.ErrShortWrite
	}
	clear(w.data)
	w.data = w.data[:0]
}

func (w *outputBuffer) Close() error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		w.flush()
		close(w.stop)
	}
	err := w.err
	w.mu.Unlock()
	<-w.done
	return err
}
