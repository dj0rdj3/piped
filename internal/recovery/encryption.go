// Package recovery creates and validates encrypted installation snapshots.
package recovery

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const archiveMagic = "PIPED-RECOVERY\x00\x01"
const frameSize = 64 * 1024

var ErrArchive = errors.New("invalid recovery archive or passphrase")

func archiveCipher(passphrase, salt []byte) (cipher.AEAD, error) {
	if len(passphrase) < 12 || len(passphrase) > 1024 || !utf8.Valid(passphrase) || bytes.ContainsAny(passphrase, "\x00\r\n") {
		return nil, errors.New("recovery passphrase must contain 12-1024 UTF-8 bytes without nulls or line breaks")
	}
	key := argon2.IDKey(passphrase, salt, 3, 64*1024, 1, 32)
	defer clear(key)
	// Argon2id always returns the requested 32-byte AES key.
	block, _ := aes.NewCipher(key)
	return cipher.NewGCMWithRandomNonce(block)
}

// sealArchive authenticates each bounded frame, its position, the complete
// header, and an explicit final frame. Truncation/reordering cannot authenticate.
func sealArchive(ctx context.Context, output io.Writer, input io.Reader, passphrase []byte) error {
	header := make([]byte, len(archiveMagic)+16)
	copy(header, archiveMagic)
	_, _ = rand.Read(header[len(archiveMagic):])
	aead, err := archiveCipher(passphrase, header[len(archiveMagic):])
	if err != nil {
		return err
	}
	if _, err := output.Write(header); err != nil {
		return err
	}
	buffer := make([]byte, frameSize)
	defer clear(buffer)
	for index := uint64(0); ; index++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		count, readErr := io.ReadFull(input, buffer)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return readErr
		}
		aad := binary.BigEndian.AppendUint64(bytes.Clone(header), index)
		encrypted := aead.Seal(nil, nil, buffer[:count], aad)                                  // #nosec G407 -- NewGCMWithRandomNonce generates and prepends a fresh nonce; this API requires an empty nonce argument.
		if err := binary.Write(output, binary.BigEndian, uint32(len(encrypted))); err != nil { // #nosec G115 -- A plaintext frame is at most 65536 bytes and this AES-GCM implementation adds 28 bytes.
			return err
		}
		if _, err := output.Write(encrypted); err != nil {
			return err
		}
		if count == 0 {
			return nil
		}
	}
}

func openArchive(ctx context.Context, output io.Writer, input io.Reader, passphrase []byte) error {
	header := make([]byte, len(archiveMagic)+16)
	if _, err := io.ReadFull(input, header); err != nil || string(header[:len(archiveMagic)]) != archiveMagic {
		return ErrArchive
	}
	aead, err := archiveCipher(passphrase, header[len(archiveMagic):])
	if err != nil {
		return err
	}
	for index := uint64(0); ; index++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		var size uint32
		if err := binary.Read(input, binary.BigEndian, &size); err != nil {
			return ErrArchive
		}
		if int64(size) < int64(aead.Overhead()) || int64(size) > frameSize+int64(aead.Overhead()) {
			return ErrArchive
		}
		encrypted := make([]byte, size)
		if _, err := io.ReadFull(input, encrypted); err != nil {
			return ErrArchive
		}
		aad := binary.BigEndian.AppendUint64(bytes.Clone(header), index)
		plain, err := aead.Open(nil, nil, encrypted, aad)
		if err != nil {
			return ErrArchive
		}
		if len(plain) == 0 {
			var tail [1]byte
			if count, err := input.Read(tail[:]); count != 0 || err != io.EOF {
				return ErrArchive
			}
			return nil
		}
		_, err = output.Write(plain)
		clear(plain)
		if err != nil {
			return err
		}
	}
}
