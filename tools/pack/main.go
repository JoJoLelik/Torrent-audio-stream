// Command pack puts files into a .zip or .tar.gz under one folder, so that
// unpacking gives a folder with the program, and its data next to it.
//
//	go run ./tools/pack -o dist/tas-1.0.0-windows-amd64.zip -dir tas-1.0.0 \
//	    dist/windows_amd64/tas.exe=tas.exe packaging/QUICKSTART.md=QUICKSTART.md
//
// Each argument is source=name; a name without an extension, or .exe, is
// executable in the archive. Go's own archive packages: no zip or
// tar needed on the machine that builds.
package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"
)

func main() {
	out := flag.String("o", "", "the archive to write: .zip or .tar.gz")
	dir := flag.String("dir", "", "the folder in the archive the files go in")
	flag.Parse()
	if *out == "" || *dir == "" || flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: pack -o out.zip|out.tar.gz -dir folder source=name ...")
		os.Exit(2)
	}
	if err := pack(*out, *dir, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "pack:", err)
		os.Remove(*out)
		os.Exit(1)
	}
}

type entry struct {
	src, name string
	exec      bool
}

func pack(out, dir string, args []string) error {
	var es []entry
	for _, a := range args {
		src, name, ok := strings.Cut(a, "=")
		if !ok {
			src, name = a, path.Base(a)
		}
		ext := path.Ext(name)
		es = append(es, entry{src: src, name: path.Join(dir, name), exec: ext == "" || ext == ".exe"})
	}
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	switch {
	case strings.HasSuffix(out, ".zip"):
		err = writeZip(f, es)
	case strings.HasSuffix(out, ".tar.gz"):
		err = writeTarGz(f, es)
	default:
		err = fmt.Errorf("%s: want .zip or .tar.gz", out)
	}
	if err != nil {
		return err
	}
	return f.Close()
}

func writeZip(w io.Writer, es []entry) error {
	z := zip.NewWriter(w)
	for _, e := range es {
		b, fi, err := read(e.src)
		if err != nil {
			return err
		}
		// UTC: the MS-DOS time field is wall-clock time, and next to the UTC
		// extended timestamp a local one gives away the builder's time zone.
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate, Modified: fi.ModTime().UTC()}
		mode := os.FileMode(0o644)
		if e.exec {
			mode = 0o755
		}
		h.SetMode(mode)
		fw, err := z.CreateHeader(h)
		if err != nil {
			return err
		}
		if _, err := fw.Write(b); err != nil {
			return err
		}
	}
	return z.Close()
}

func writeTarGz(w io.Writer, es []entry) error {
	gz := gzip.NewWriter(w)
	t := tar.NewWriter(gz)
	for _, e := range es {
		b, fi, err := read(e.src)
		if err != nil {
			return err
		}
		mode := int64(0o644)
		if e.exec {
			mode = 0o755
		}
		h := &tar.Header{Name: e.name, Mode: mode, Size: int64(len(b)), ModTime: fi.ModTime().UTC().Truncate(time.Second), Format: tar.FormatPAX}
		if err := t.WriteHeader(h); err != nil {
			return err
		}
		if _, err := t.Write(b); err != nil {
			return err
		}
	}
	if err := t.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func read(src string) ([]byte, os.FileInfo, error) {
	fi, err := os.Stat(src)
	if err != nil {
		return nil, nil, err
	}
	b, err := os.ReadFile(src)
	return b, fi, err
}
