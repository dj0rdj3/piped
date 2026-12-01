package credentials

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"testing"
)

type interruptedEntropy struct {
	source    io.Reader
	remaining int
}

func (r *interruptedEntropy) Read(data []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if len(data) > r.remaining {
		data = data[:r.remaining]
	}
	n, err := r.source.Read(data)
	r.remaining -= n
	return n, err
}

func TestKeyGenerationAndSerializationEntropyFailuresPublishNoCredential(t *testing.T) {
	for _, available := range []int{0, 32} {
		t.Run(fmt.Sprintf("available entropy %d", available), func(t *testing.T) {
			service, actor, _ := fixture(t)
			original := rand.Reader
			// This API explicitly accepts a reader. Limit only this serial test's key
			// generation/marshalling source, then restore it before fixture inspection.
			rand.Reader = &interruptedEntropy{source: original, remaining: available}
			defer func() { rand.Reader = original }()
			_, err := service.Create(context.Background(), actor, CreateInput{Name: "Interrupted fixture", Mode: "generate"})
			rand.Reader = original
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatal("entropy failure was swallowed", available, err)
			}
			credentials, err := service.List(context.Background(), actor)
			if err != nil || len(credentials) != 0 || len(service.workers) != 0 {
				t.Fatal("failed key generation published secret material or leaked capacity", err)
			}
		})
	}
}

func TestImportRejectsOtherwiseValidRSAKeyBelowDocumentedMinimum(t *testing.T) {
	service, actor, _ := fixture(t)
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.Create(context.Background(), actor, CreateInput{Name: "Weak fixture", Mode: "import", PrivateKey: encodedKey(t, key, "")})
	if !errors.Is(err, ErrInput) {
		t.Fatal("RSA key below 2048 bits accepted", err)
	}
	credentials, err := service.List(context.Background(), actor)
	if err != nil || len(credentials) != 0 {
		t.Fatal("rejected weak key persisted", err)
	}
}
