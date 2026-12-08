package recovery

import (
	"archive/tar"
	"io"
)

const maxEncryptedRecoveryBytes = 2 * maxRecoveryBytes

// Generated and received members share one namespace and aggregate budget.
// The stream budget also accounts for tar headers and extended metadata.
type archiveBudget struct {
	files int
	bytes int64
}

func (budget *archiveBudget) accept(header *tar.Header) error {
	if budget.files >= maxRecoveryFiles || !validMember(header.Name) || header.Typeflag != tar.TypeReg || header.Size < 0 || header.Size > maxRecoveryBytes-budget.bytes {
		return ErrArchive
	}
	if header.Name == "manifest.json" && header.Size > 64*1024 || header.Name == "configuration.env" && header.Size > 4096 || header.Name == "trusted-ca.pem" && header.Size > 1024*1024 {
		return ErrArchive
	}
	budget.files++
	budget.bytes += header.Size
	return nil
}

type archiveStreamWriter struct {
	io.Writer
	remaining int64
}

func (writer *archiveStreamWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > writer.remaining {
		return 0, ErrArchive
	}
	written, err := writer.Writer.Write(data)
	writer.remaining -= int64(written)
	if err == nil && written != len(data) {
		err = io.ErrShortWrite
	}
	return written, err
}
