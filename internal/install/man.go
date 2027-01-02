package install

import (
	"archive/tar"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"

	"repo-package/internal/host"
	"repo-package/internal/match"
)

var (
	manNameRE   = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9_.+:@-]*\.([1-8])[a-z]*)(\.gz|\.bz2)?$`)
	manLocaleRE = regexp.MustCompile(`(?:^|/)man/([a-z]{2,3}(?:[_.@][A-Za-z0-9_.@-]+)?)/man[1-8][a-z]*/[^/]+$`)
	// A page has a title line, or only includes another page.
	manTextRE = regexp.MustCompile(`(?m)^(\.TH[ \t]|\.Dd[ \t]|\.so[ \t]+\S)`)
)

// maxManPage is far above any real page.
const maxManPage = 8 << 20

// collectMan writes the man pages in the archive, uncompressed, to a tar file
// laid out like a man directory. It returns their paths; without any there is
// no tar file. The content decides, since names like libtool.so.1 or tool-1.2.3
// look like pages too.
func collectMan(archive string, kind match.Kind, out string) ([]string, error) {
	var pages []string
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	seen := map[string]bool{}
	err := walk(archive, kind, func(e entry, r io.Reader) (bool, error) {
		m := manNameRE.FindStringSubmatch(path.Base(e.name))
		if m == nil {
			return false, nil
		}
		// Built from checked parts only: names inside the archive never become paths.
		dir := "man" + m[2]
		if l := manLocaleRE.FindStringSubmatch(e.name); l != nil {
			dir = l[1] + "/" + dir
		}
		name := dir + "/" + m[1]
		if seen[name] {
			return false, nil
		}
		text, ok := readMan(r, m[3])
		if !ok {
			return false, nil
		}
		seen[name] = true
		pages = append(pages, name)
		err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(text)), Typeflag: tar.TypeReg})
		if err == nil {
			_, err = w.Write(text)
		}
		return false, err
	})
	if err = errors.Join(err, w.Close()); err != nil || len(pages) == 0 {
		return nil, err
	}
	return pages, os.WriteFile(out, b.Bytes(), 0o600)
}

func readMan(r io.Reader, ext string) ([]byte, bool) {
	switch ext {
	case ".gz":
		z, err := gzip.NewReader(r)
		if err != nil {
			return nil, false
		}
		r = z
	case ".bz2":
		r = bzip2.NewReader(r)
	}
	b, err := io.ReadAll(io.LimitReader(r, maxManPage+1))
	if err != nil || len(b) > maxManPage || bytes.IndexByte(b, 0) >= 0 || !manTextRE.Match(b) {
		return nil, false
	}
	return b, true
}

// manDir is where man looks for the pages of a program in dest, or "". On most
// systems man searches X/share/man for every X/bin in the PATH.
func manDir(dest, os string, user bool) string {
	prefix, last := path.Split(path.Clean(dest))
	if prefix = path.Clean(prefix); prefix == "/" || last != "bin" && last != "sbin" {
		return ""
	}
	if os == "openbsd" && !user {
		return path.Join(prefix, "man")
	}
	return path.Join(prefix, "share/man")
}

// runner is Host.Run or Host.RunRoot.
type runner = func(context.Context, string) (string, error)

// man installs the man pages of the archive and returns a text for the result.
// The program itself is in place by now, so a problem here is only a note.
func (j *job) man(archive, dest string, info host.Info, run runner) string {
	j.n++
	file := filepath.Join(j.Dir, fmt.Sprintf("man-%d.tar", j.n))
	pages, err := collectMan(archive, j.kind, file)
	if err != nil {
		j.note("man pages not installed: %v", err)
		return ""
	}
	if len(pages) == 0 {
		return ""
	}
	dir := manDir(dest, info.Platform.OS, j.t.User)
	if dir == "" {
		j.note("man pages not installed: %s has no matching man directory (only a directory named bin has)", dest)
		return ""
	}
	if err := j.putMan(file, dir, run); err != nil {
		j.note("man pages not installed in %s: %v", dir, err)
		return ""
	}
	if info.Platform.OS == "openbsd" && dir != "/usr/local/man" {
		j.note("to let man find the pages: export MANPATH=%s:", dir)
	}
	s := "s"
	if len(pages) == 1 {
		s = ""
	}
	return fmt.Sprintf(", %d man page%s in %s", len(pages), s, dir)
}

func (j *job) putMan(file, dir string, run runner) error {
	tmp, remove, err := j.h.TempDir(j.ctx)
	if err != nil {
		return err
	}
	defer remove()
	remote := path.Join(tmp, "man.tar")
	if err := j.h.Put(j.ctx, file, remote); err != nil {
		return err
	}
	// -o: files belong to whoever runs this, not to an owner from the archive.
	_, err = run(j.ctx, fmt.Sprintf(`set -e
umask 022
mkdir -p %s
cd %s
tar -xof %s`, host.Quote(dir), host.Quote(dir), host.Quote(remote)))
	return err
}
