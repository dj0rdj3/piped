package secrets

import (
	"bytes"
	"errors"
	"testing"
)

func TestAuthenticatedEncryption(t *testing.T) {
	key := bytes.Repeat([]byte{42}, 32)
	v, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	clear(key) // New retains its own expanded cipher key.
	plain := []byte("private key and passphrase")
	a, b := v.Seal("credential:1:secret", plain), v.Seal("credential:1:secret", plain)
	if bytes.Equal(a, b) || bytes.Contains(a, plain) {
		t.Fatal("non-random or exposed ciphertext")
	}
	got, err := v.Open("credential:1:secret", a)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("round trip: %q %v", got, err)
	}
	wrong, _ := New(make([]byte, 32))
	if _, err := wrong.Open("credential:1:secret", a); !errors.Is(err, ErrDecrypt) {
		t.Fatal("wrong key accepted")
	}
	for _, purpose := range []string{"credential:2:secret", "credential:1:password", ""} {
		if _, err := v.Open(purpose, a); !errors.Is(err, ErrDecrypt) {
			t.Fatal("wrong context accepted")
		}
	}
	for i := range a {
		tampered := bytes.Clone(a)
		tampered[i] ^= 1
		if _, err := v.Open("credential:1:secret", tampered); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("tampering accepted at byte %d", i)
		}
	}
	for i := 0; i < len(a); i++ {
		if _, err := v.Open("credential:1:secret", a[:i]); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("truncation accepted at %d", i)
		}
	}
	for _, size := range []int{0, 16, 24, 31, 33} {
		if _, err := New(make([]byte, size)); err == nil {
			t.Fatalf("accepted key length %d", size)
		}
	}
}
