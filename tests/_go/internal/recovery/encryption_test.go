package recovery

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

var errFixture = errors.New("fixture I/O failure")

func TestRecoveryFramesUseFreshNoncesAndAuthenticateTheirPosition(t *testing.T) {
	password := []byte("independent recovery passphrase")
	var encrypted bytes.Buffer
	if err := sealArchive(context.Background(), &encrypted, bytes.NewReader(bytes.Repeat([]byte{'x'}, 2*65536)), password); err != nil {
		t.Fatal(err)
	}
	data := encrypted.Bytes()
	first := len("PIPED-RECOVERY\x00\x01") + 16
	firstSize := int(binary.BigEndian.Uint32(data[first : first+4]))
	second := first + 4 + firstSize
	secondSize := int(binary.BigEndian.Uint32(data[second : second+4]))
	end := second + 4 + secondSize
	if firstSize != 65564 || secondSize != 65564 || bytes.Equal(data[first+4:first+16], data[second+4:second+16]) {
		t.Fatal("equal frames reused a nonce or exceeded the protocol bound")
	}
	reordered := append(bytes.Clone(data[:first]), data[second:end]...)
	reordered = append(reordered, data[first:second]...)
	reordered = append(reordered, data[end:]...)
	for _, damaged := range [][]byte{reordered, data[:end]} {
		if err := openArchive(context.Background(), io.Discard, bytes.NewReader(damaged), password); !errors.Is(err, ErrArchive) {
			t.Fatal("reordered frames or a missing final frame authenticated", err)
		}
	}
}

type failedReader struct{}

func (failedReader) Read([]byte) (int, error) { return 0, errFixture }

type failedWriter struct{ remaining int }

func (w *failedWriter) Write(data []byte) (int, error) {
	if w.remaining < len(data) {
		return 0, errFixture
	}
	w.remaining -= len(data)
	return len(data), nil
}

func TestEncryptedFramesPreserveLargeBinaryDataAndRejectTampering(t *testing.T) {
	passphrase := []byte("a separate recovery passphrase")
	plain := bytes.Repeat([]byte("secret\x00\xff\n"), 20000)
	var encrypted, decoded bytes.Buffer
	if err := sealArchive(context.Background(), &encrypted, bytes.NewReader(plain), passphrase); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted.Bytes(), plain[:32]) {
		t.Fatal("plaintext exposed")
	}
	if err := openArchive(context.Background(), &decoded, bytes.NewReader(encrypted.Bytes()), passphrase); err != nil || !bytes.Equal(decoded.Bytes(), plain) {
		t.Fatal("binary roundtrip failed", err)
	}
	for _, change := range []func([]byte) []byte{
		func(data []byte) []byte { data[0] ^= 1; return data },
		func(data []byte) []byte { data[len(archiveMagic)] ^= 1; return data },
		func(data []byte) []byte { data[len(data)-1] ^= 1; return data },
		func(data []byte) []byte { return data[:len(data)-1] },
		func(data []byte) []byte { return append(data, 0) },
		func(data []byte) []byte {
			binary.BigEndian.PutUint32(data[len(archiveMagic)+16:], 0xffffffff)
			return data
		},
		func(data []byte) []byte { return data[:len(archiveMagic)+16] },
	} {
		if err := openArchive(context.Background(), io.Discard, bytes.NewReader(change(bytes.Clone(encrypted.Bytes()))), passphrase); err == nil {
			t.Fatal("damaged archive accepted")
		}
	}
	if err := openArchive(context.Background(), io.Discard, bytes.NewReader(encrypted.Bytes()), []byte("a different recovery passphrase")); !errors.Is(err, ErrArchive) {
		t.Fatal("wrong passphrase accepted", err)
	}
}

func TestRecoveryEncryptionRejectsInvalidSecretsCancellationAndIOFailures(t *testing.T) {
	for _, password := range [][]byte{nil, []byte("short"), bytes.Repeat([]byte{'x'}, 1025), []byte("invalid\x00password"), []byte("invalid\xffpassword")} {
		if err := sealArchive(context.Background(), io.Discard, bytes.NewReader(nil), password); err == nil {
			t.Fatal("invalid passphrase accepted")
		}
	}
	password := []byte("fixture recovery password")
	if err := sealArchive(context.Background(), io.Discard, failedReader{}, password); !errors.Is(err, errFixture) {
		t.Fatal(err)
	}
	for _, remaining := range []int{0, len(archiveMagic) + 16, len(archiveMagic) + 20} {
		if err := sealArchive(context.Background(), &failedWriter{remaining: remaining}, bytes.NewReader([]byte("payload")), password); !errors.Is(err, errFixture) {
			t.Fatal(err)
		}
	}
	var encrypted bytes.Buffer
	if err := sealArchive(context.Background(), &encrypted, bytes.NewReader([]byte("payload")), password); err != nil {
		t.Fatal(err)
	}
	if err := openArchive(context.Background(), &failedWriter{}, bytes.NewReader(encrypted.Bytes()), password); !errors.Is(err, errFixture) {
		t.Fatal(err)
	}
	if err := openArchive(context.Background(), io.Discard, bytes.NewReader(encrypted.Bytes()), []byte("short")); err == nil {
		t.Fatal("short decrypt passphrase accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sealArchive(ctx, io.Discard, bytes.NewReader(nil), password); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := openArchive(ctx, io.Discard, bytes.NewReader(encrypted.Bytes()), password); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
