package recovery

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"testing"
)

func TestNestedSnapshotExpansionHasAnIndependentAggregateBudget(t *testing.T) {
	for _, size := range []int{0, 63, 64, 65, 1024 * 1024} {
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		if _, err := writer.Write(bytes.Repeat([]byte("x"), size)); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		decoded, err := gzip.NewReader(bytes.NewReader(compressed.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		bounded := &snapshotBudgetReader{input: decoded, remaining: 64}
		if n, err := bounded.Read(nil); err != nil || n != 0 {
			t.Fatal(n, err)
		}
		restored, err := io.ReadAll(bounded)
		if size <= 64 {
			if err != nil || len(restored) != size {
				t.Fatalf("valid boundary rejected: size=%d got=%d error=%v", size, len(restored), err)
			}
		} else if !errors.Is(err, ErrArchive) || len(restored) > 64 {
			t.Fatalf("accepted expansion: size=%d got=%d error=%v", size, len(restored), err)
		}
		decoded.Close()
	}
	// Count all members of a concatenated gzip stream, even when each member is
	// individually small and every decoded record would fit the line bound.
	var concatenated bytes.Buffer
	for range 2 {
		compressed := gzip.NewWriter(&concatenated)
		compressed.Write(bytes.Repeat([]byte("x"), 40))
		compressed.Close()
	}
	decoded, err := gzip.NewReader(&concatenated)
	if err != nil {
		t.Fatal(err)
	}
	defer decoded.Close()
	if _, err := io.Copy(io.Discard, &snapshotBudgetReader{input: decoded, remaining: 64}); !errors.Is(err, ErrArchive) {
		t.Fatal("concatenated members escaped the aggregate budget", err)
	}
}

func TestSnapshotExportAndImportAgreeOnExactDecodedLimits(t *testing.T) {
	var output bytes.Buffer
	writer := &snapshotBudgetWriter{output: &output, remaining: 64}
	for range 4 {
		if n, err := writer.Write(bytes.Repeat([]byte("x"), 16)); err != nil || n != 16 {
			t.Fatal(n, err)
		}
	}
	if n, err := writer.Write([]byte("overflow")); n != 0 || !errors.Is(err, ErrArchive) {
		t.Fatal("export exceeded the import budget", n, err)
	}
	if output.Len() != 64 {
		t.Fatal("failed write changed accepted snapshot")
	}
	failure := errors.New("fixture write failed")
	broken := &snapshotBudgetWriter{output: budgetFailureWriter{failure}, remaining: 64}
	if _, err := broken.Write([]byte("data")); !errors.Is(err, failure) {
		t.Fatal("writer error lost", err)
	}
	reader := &snapshotBudgetReader{input: budgetFailureReader{failure}, remaining: 64}
	if _, err := reader.Read(make([]byte, 16)); !errors.Is(err, failure) {
		t.Fatal("reader error lost", err)
	}
}

type budgetFailureWriter struct{ err error }

func (writer budgetFailureWriter) Write([]byte) (int, error) { return 0, writer.err }

type budgetFailureReader struct{ err error }

func (reader budgetFailureReader) Read([]byte) (int, error) { return 0, reader.err }
