package recovery

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"testing"
)

type shortArchiveWrite struct{}

func (shortArchiveWrite) Write([]byte) (int, error) { return 1, nil }

func TestArchiveStreamBudgetIncludesHeadersAndRejectsShortWrites(t *testing.T) {
	var output bytes.Buffer
	writer := &archiveStreamWriter{Writer: &output, remaining: 16}
	if count, err := writer.Write(bytes.Repeat([]byte{'a'}, 17)); count != 0 || !errors.Is(err, ErrArchive) || output.Len() != 0 {
		t.Fatal("oversized write consumed output or budget", count, err)
	}
	if count, err := writer.Write(bytes.Repeat([]byte{'b'}, 16)); count != 16 || err != nil || output.String() != "bbbbbbbbbbbbbbbb" {
		t.Fatal("exact stream boundary changed bytes", count, err)
	}
	if count, err := writer.Write([]byte{'c'}); count != 0 || !errors.Is(err, ErrArchive) || output.Len() != 16 {
		t.Fatal("archive stream exceeded its byte budget", count, err)
	}
	for _, fixture := range []struct {
		output io.Writer
		want   error
	}{{&failedWriter{}, errFixture}, {shortArchiveWrite{}, io.ErrShortWrite}} {
		writer := &archiveStreamWriter{Writer: fixture.output, remaining: 16}
		if _, err := writer.Write([]byte("payload")); !errors.Is(err, fixture.want) {
			t.Fatal("archive write failure was hidden", err)
		}
	}
	writer = &archiveStreamWriter{Writer: io.Discard, remaining: 511}
	archive := &archiveWriter{Writer: tar.NewWriter(writer)}
	if err := archive.WriteHeader(&tar.Header{Name: "manifest.json", Typeflag: tar.TypeReg}); !errors.Is(err, ErrArchive) {
		t.Fatal("tar header bytes were omitted from the stream budget", err)
	}
}

func TestArchiveMemberBudgetRejectsUnsafeNamesAndOversizedControlFiles(t *testing.T) {
	for _, header := range []tar.Header{
		{Name: "plugins/../escape", Typeflag: tar.TypeReg},
		{Name: "plugins/link", Typeflag: tar.TypeSymlink},
		{Name: "plugin-data/config/state", Typeflag: tar.TypeReg, Size: -1},
		{Name: "plugin-data/config/state", Typeflag: tar.TypeReg, Size: (1 << 40) + 1},
		{Name: "manifest.json", Typeflag: tar.TypeReg, Size: 65537},
		{Name: "configuration.env", Typeflag: tar.TypeReg, Size: 4097},
		{Name: "trusted-ca.pem", Typeflag: tar.TypeReg, Size: 1048577},
	} {
		budget := archiveBudget{}
		if err := budget.accept(&header); !errors.Is(err, ErrArchive) || budget.files != 0 || budget.bytes != 0 {
			t.Fatal("unsafe member consumed the archive budget", header.Name, header.Size, err)
		}
	}
}
