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

// wanted is a program to take out of an archive.
type wanted struct {
	pattern string // matches the whole base name
	hint    string // what to do when it is not found
	out     string // local file to write
}

// libraryRE matches shared libraries, which are often marked executable.
var libraryRE = regexp.MustCompile(`\.(so|dylib)(\.|$)`)

// extract finds the one file for each wanted program and writes it out. Names
// inside the archive never become paths. It also returns the names of compiled
// programs nobody asked for.
func extract(archive string, kind match.Kind, want []wanted) (others []string, err error) {
	var all, programs []entry
	err = walk(archive, kind, func(e entry, r io.Reader) (bool, error) {
		all = append(all, e)
		if e.exec && !libraryRE.MatchString(path.Base(e.name)) {
			magic := make([]byte, 4)
			if _, err := io.ReadFull(r, magic); err == nil && compiled(magic) {
				programs = append(programs, e)
			}
		}
		return false, nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", filepath.Base(archive), err)
	}
	outs := map[entry]string{}
	for _, w := range want {
		e, err := find(filepath.Base(archive), all, w)
		if err != nil {
			return nil, err
		}
		if outs[e] != "" {
			return nil, fmt.Errorf("%s in %s matches two of the programs to install", e.name, filepath.Base(archive))
		}
		outs[e] = w.out
	}
	for _, e := range programs {
		if outs[e] == "" {
			others = append(others, path.Base(e.name))
		}
	}
	return others, walk(archive, kind, func(e entry, r io.Reader) (bool, error) {
		out := outs[e]
		if out == "" {
			return false, nil
		}
		delete(outs, e)
		f, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o700)
		if err != nil {
			return true, err
		}
		_, err = io.Copy(f, r)
		return len(outs) == 0, errors.Join(err, f.Close())
	})
}

// find returns the one entry that w asks for.
func find(archive string, all []entry, w wanted) (entry, error) {
	re, err := regexp.Compile("^(?:" + w.pattern + ")$")
	if err != nil {
		return entry{}, fmt.Errorf("bad srcbin: %w", err)
	}
	var found, x, rest []entry
	for _, e := range all {
		if re.MatchString(path.Base(e.name)) {
			found = append(found, e)
		}
	}
	show := found
	if len(found) == 0 {
		show = all
	}
	for _, e := range show {
		if e.exec {
			x = append(x, e)
		} else {
			rest = append(rest, e)
		}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	if len(found) > 1 && len(x) == 1 {
		// Shell completions often share the binary's name but are not executable.
		return x[0], nil
	}
	return entry{}, fmt.Errorf("%d files in %s match %q; %s. Files: %s",
		len(found), archive, w.pattern, w.hint, list(append(x, rest...)))
}

// compiled reports whether a file starts like an ELF or Mach-O program.
func compiled(magic []byte) bool {
	switch string(magic) {
	case "\x7fELF", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe":
		return true
	}
	return false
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
	defer func() { _ = done() }() // stopping early is not an error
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

// decompress returns a reader and a function to call at the end, which reports
// damage that the reader could not.
func decompress(f *os.File, name string) (io.Reader, func() error, error) {
	none := func() error { return nil }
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

// unpack writes the decompressed content of a single compressed file to out.
func unpack(file, out string) error {
	in, err := os.Open(file)
	if err != nil {
		return err
	}
	defer in.Close()
	f, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	r, done, err := decompress(in, strings.ToLower(file))
	if err == nil {
		_, err = io.Copy(f, r)
		err = errors.Join(err, done())
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("unpacking %s: %w", filepath.Base(file), err)
	}
	return nil
}

// pipe decompresses with a program on this machine: Go has no xz or zstd.
func pipe(f *os.File, tool string) (io.Reader, func() error, error) {
	cmd := exec.Command(tool, "-dc")
	cmd.Stdin = f
	r, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return nil, nil, fmt.Errorf("this archive needs the %s program here: %w", tool, err)
	}
	return r, func() error {
		r.Close()
		if err := cmd.Wait(); err != nil {
			return fmt.Errorf("%s: %w", tool, err)
		}
		return nil
	}, nil
}
