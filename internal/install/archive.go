package install

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"repo-package/internal/match"
)

type entry struct {
	name string
	exec bool
}

// ExtractBinary finds the one file in the archive whose base name matches
// pattern and writes it to out. Names inside the archive never become paths.
func ExtractBinary(archive string, kind match.Kind, pattern, out string) error {
	re, err := regexp.Compile("^(?:" + pattern + ")$")
	if err != nil {
		return fmt.Errorf("bad srcbin: %w", err)
	}
	var all, found []entry
	err = walk(archive, kind, func(e entry, _ io.Reader) (bool, error) {
		all = append(all, e)
		if re.MatchString(path.Base(e.name)) {
			found = append(found, e)
		}
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("reading %s: %w", filepath.Base(archive), err)
	}
	if len(found) > 1 {
		// Shell completions often share the binary's name but are not executable.
		var x []entry
		for _, e := range found {
			if e.exec {
				x = append(x, e)
			}
		}
		if len(x) == 1 {
			found = x
		}
	}
	if len(found) != 1 {
		show := found
		if len(found) == 0 {
			show = all
		}
		return fmt.Errorf("%d files in %s match %q; set srcbin in the config. Files: %s",
			len(found), filepath.Base(archive), pattern, list(show))
	}
	return walk(archive, kind, func(e entry, r io.Reader) (bool, error) {
		if e != found[0] {
			return false, nil
		}
		f, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o700)
		if err != nil {
			return true, err
		}
		_, err = io.Copy(f, r)
		return true, errors.Join(err, f.Close())
	})
}

func list(es []entry) string {
	var n []string
	for i, e := range es {
		if i == 12 {
			n = append(n, fmt.Sprintf("and %d more", len(es)-i))
			break
		}
		n = append(n, e.name)
	}
	return strings.Join(n, ", ")
}

// walk calls fn for each regular file until it returns true or an error.
func walk(archive string, kind match.Kind, fn func(entry, io.Reader) (bool, error)) error {
	if kind == match.Zip {
		z, err := zip.OpenReader(archive)
		if err != nil {
			return err
		}
		defer z.Close()
		for _, f := range z.File {
			if !f.Mode().IsRegular() {
				continue
			}
			r, err := f.Open()
			if err != nil {
				return err
			}
			stop, err := fn(entry{f.Name, f.Mode()&0o111 != 0}, r)
			r.Close()
			if stop || err != nil {
				return err
			}
		}
		return nil
	}
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	r, done, err := decompress(f, strings.ToLower(archive))
	if err != nil {
		return err
	}
	defer done()
	t := tar.NewReader(r)
	for {
		h, err := t.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if stop, err := fn(entry{h.Name, h.Mode&0o111 != 0}, t); stop || err != nil {
			return err
		}
	}
}

func decompress(f *os.File, name string) (io.Reader, func(), error) {
	none := func() {}
	switch {
	case strings.HasSuffix(name, "gz"):
		r, err := gzip.NewReader(f)
		return r, none, err
	case strings.HasSuffix(name, "bz2"):
		return bzip2.NewReader(f), none, nil
	case strings.HasSuffix(name, "xz"):
		return pipe(f, "xz")
	case strings.HasSuffix(name, "zst"):
		return pipe(f, "zstd")
	}
	return f, none, nil
}

// pipe decompresses with a program on this machine: Go has no xz or zstd.
func pipe(f *os.File, tool string) (io.Reader, func(), error) {
	cmd := exec.Command(tool, "-dc")
	cmd.Stdin = f
	r, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return nil, nil, fmt.Errorf("this archive needs the %s program here: %w", tool, err)
	}
	return r, func() { r.Close(); _ = cmd.Wait() }, nil
}
