package install

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"repo-package/internal/match"
)

func gz(s string) string {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte(s))
	z.Close()
	return b.String()
}

func TestCollectMan(t *testing.T) {
	d := t.TempDir()
	page := ".\\\" made by hand\n.TH TOOL 1\n.SH NAME\ntool\n"
	ms := []member{
		{"tool-2.0/tool", "\x7fELF\x00\n.TH X\n", 0o755},
		{"tool-2.0/tool-1.2.3", "\x7fELF\x00\n.TH X\n", 0o755},
		{"tool-2.0/libtool.so.1", "\x7fELF\x00", 0o755},
		{"tool-2.0/notes.1", "Changes in version 1\n", 0o644},
		{"tool-2.0/tool.9", page, 0o644},
		{"tool-2.0/doc/tool.1", page, 0o644},
		{"tool-2.0/other/tool.1", ".TH SECOND 1\n", 0o644},
		{"tool-2.0/man/man5/tool.conf.5.gz", gz(".Dd today\n.Dt TOOL 5\n"), 0o644},
		{"tool-2.0/share/man/pt_BR/man1/tool.1", ".TH FERRAMENTA 1\n", 0o644},
		{"tool-2.0/man/man1/tool-run.1", ".so man1/tool.1\n", 0o644},
		{"../../../etc/man1/evil.1", page, 0o644},
		{"tool-2.0/-rf.1", page, 0o644},
		{"tool-2.0/broken.1.gz", "no gzip", 0o644},
	}
	want := "man1/tool.1 man5/tool.conf.5 pt_BR/man1/tool.1 man1/tool-run.1 man1/evil.1"
	tgz, zp, out := filepath.Join(d, "a.tar.gz"), filepath.Join(d, "a.zip"), filepath.Join(d, "man.tar")
	writeTar(t, tgz, ms)
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, m := range ms {
		w, _ := z.Create(m.name)
		_, _ = w.Write([]byte(m.body))
	}
	z.Close()
	_ = os.WriteFile(zp, b.Bytes(), 0o600)
	for file, kind := range map[string]match.Kind{tgz: match.Tar, zp: match.Zip} {
		got, err := collectMan(file, kind, out)
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("%s: %v %v", kind, got, err)
		}
		f, err := os.Open(out)
		if err != nil {
			t.Fatal(err)
		}
		r, files := tar.NewReader(f), map[string]string{}
		for h, err := r.Next(); err == nil; h, err = r.Next() {
			body, _ := io.ReadAll(r)
			files[h.Name] = string(body)
			if h.Mode != 0o644 || h.Uid != 0 {
				t.Errorf("%s: mode %o uid %d", h.Name, h.Mode, h.Uid)
			}
		}
		f.Close()
		if len(files) != 5 || files["man1/tool.1"] != page || !strings.HasPrefix(files["man5/tool.conf.5"], ".Dd") {
			t.Errorf("%s: %q", kind, files)
		}
		os.Remove(out)
	}
	none := filepath.Join(d, "none.tar.gz")
	writeTar(t, none, ms[:4])
	if got, err := collectMan(none, match.Tar, out); len(got) != 0 || err != nil {
		t.Errorf("none: %v %v", got, err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("tar file written without pages")
	}
}

func TestManDir(t *testing.T) {
	for _, c := range []struct {
		dest, os string
		user     bool
		want     string
	}{
		{"/usr/local/bin", "linux", false, "/usr/local/share/man"},
		{"/usr/local/bin/", "darwin", false, "/usr/local/share/man"},
		{"/usr/local/bin", "freebsd", false, "/usr/local/share/man"},
		{"/usr/local/bin", "openbsd", false, "/usr/local/man"},
		{"/home/a/.local/bin", "linux", true, "/home/a/.local/share/man"},
		{"/home/a/.local/bin", "openbsd", true, "/home/a/.local/share/man"},
		{"/usr/local/sbin", "linux", false, "/usr/local/share/man"},
		{"/opt/tools", "linux", false, ""},
		{"/bin", "linux", false, ""},
	} {
		if got := manDir(c.dest, c.os, c.user); got != c.want {
			t.Errorf("%s on %s: got %q, want %q", c.dest, c.os, got, c.want)
		}
	}
}
