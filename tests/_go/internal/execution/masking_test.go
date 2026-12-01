package execution

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"piped/internal/secrets"
)

func TestSecretMaskingAcrossEveryPacketBoundary(t *testing.T) {
	input := "before abcdef and abc and \u65e5\u672c\r\nsecret after"
	expected := "before [REDACTED] and [REDACTED] and [REDACTED] after"
	for split := 0; split <= len(input); split++ {
		var output bytes.Buffer
		writer, err := newSecretWriter(&output, []secrets.Variable{{Value: []byte("abc")}, {Value: []byte("abcdef")}, {Value: []byte("\u65e5\u672c\nsecret")}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, input[:split]); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, input[split:]); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if output.String() != expected {
			t.Fatalf("split %d: %q", split, output.String())
		}
	}
}

func TestSecretMaskingKeepsPromptsLiveAndFlushesPartialValues(t *testing.T) {
	var output bytes.Buffer
	writer, err := newSecretWriter(&output, []secrets.Variable{{Value: []byte(strings.Repeat("S", 4096))}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, "Your name? "); err != nil {
		t.Fatal(err)
	}
	if output.String() != "Your name? " {
		t.Fatal("unrelated prompt withheld")
	}
	if _, err := io.WriteString(writer, "SS"); err != nil {
		t.Fatal(err)
	}
	if output.String() != "Your name? " {
		t.Fatal("secret prefix emitted prematurely")
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if output.String() != "Your name? SS" {
		t.Fatal("partial non-secret output lost")
	}
}

func TestSecretMaskingOneByteWrites(t *testing.T) {
	var output bytes.Buffer
	writer, err := newSecretWriter(&output, []secrets.Variable{{Value: []byte("same")}, {Value: []byte("same")}, {Value: []byte("same-long")}})
	if err != nil {
		t.Fatal(err)
	}
	for _, letter := range []byte("same-long same same-long") {
		if _, err := writer.Write([]byte{letter}); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if output.String() != "[REDACTED] [REDACTED] [REDACTED]" {
		t.Fatal(output.String())
	}
}

type outputFault struct {
	bytes.Buffer
	calls, rejectAt int
	err             error
}

func (w *outputFault) Write(value []byte) (int, error) {
	w.calls++
	if w.calls == w.rejectAt {
		return 0, w.err
	}
	return w.Buffer.Write(value)
}

func (w *outputFault) WriteString(value string) (int, error) { return w.Write([]byte(value)) }

func TestMaskingPropagatesOutputFailuresWithoutLeakingSecretValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   int
	}{{"prefix", 1}, {"redaction", 2}, {"suffix", 3}} {
		t.Run(tc.name, func(t *testing.T) {
			failure := errors.New("persist output failed")
			output := &outputFault{rejectAt: tc.at, err: failure}
			writer, err := newSecretWriter(output, []secrets.Variable{{Name: "TOKEN", Value: []byte("private-token")}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.WriteString(writer, "before private-token after")
			if !errors.Is(err, failure) {
				t.Fatalf("output failure %d was swallowed: %v", tc.at, err)
			}
			_ = writer.Close()
			if strings.Contains(output.String(), "private-token") {
				t.Fatal("failed output emitted a secret")
			}
			for _, pattern := range writer.patterns {
				if !bytes.Equal(pattern, make([]byte, len(pattern))) {
					t.Fatal("masking pattern survived close")
				}
			}
		})
	}
}
