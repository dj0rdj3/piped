// pack-plugin builds a local plugin archive. It never installs or enables it.
package main

import (
	"archive/zip"
	"bytes"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"

	"piped/internal/plugins"
)

func main() {
	directory := flag.String("directory", "", "directory containing built plugin files")
	output := flag.String("output", "", "new .piped-plugin archive")
	flag.Parse()
	if err := pack(*directory, *output); err != nil {
		fmt.Fprintln(os.Stderr, "pack-plugin:", err)
		os.Exit(1)
	}
}

func pack(directory, output string) error {
	if directory == "" || output == "" || flag.NArg() != 0 {
		return fmt.Errorf("use -directory PATH -output PATH")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	count, total := 0, 0
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		count++
		if count > 34 || !entry.Type().IsRegular() {
			return fmt.Errorf("only regular package files are allowed")
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(io.LimitReader(f, 8*1024*1024+1))
		closeErr := f.Close()
		if readErr != nil || closeErr != nil || len(data) > 8*1024*1024 {
			return fmt.Errorf("cannot read package file within limits")
		}
		total += len(data)
		if total > 12*1024*1024 {
			return fmt.Errorf("expanded package exceeds 12 MiB")
		}
		writer, err := z.Create(name)
		if err != nil {
			return err
		}
		_, err = writer.Write(data)
		return err
	})
	if err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	p, err := plugins.Inspect(archive.Bytes())
	if err != nil {
		return err
	}
	f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600) // #nosec G304 -- The operator selects a new archive destination, created exclusively with private permissions.
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		_ = f.Close()
		if !ok {
			_ = os.Remove(output)
		}
	}()
	if _, err := f.Write(archive.Bytes()); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	ok = true
	_, err = fmt.Printf("%s@%s\n", p.Manifest.ID, p.SHA256)
	return err
}
