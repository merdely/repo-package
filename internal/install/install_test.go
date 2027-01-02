package install

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"repo-package/internal/match"
)

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		installed, wanted string
		order             int
		ok                bool
	}{
		{"2.75.1", "v2.75.1", 0, true},
		{"2.75.1-1", "v2.75.1", 0, true},
		{"0.64.0-1", "v0.64.0", 0, true},
		{"1:2.0-3ubuntu1~22.04", "2.0", 0, true},
		{"2.9.0", "v2.10.0", -1, true},
		{"2.10.0", "v2.9.9", 1, true},
		{"1.7", "jq-1.7.1", -1, true},
		{"1.7", "v1.7.0", 0, true},
		{"1.0~rc1", "v1.0-rc1", 0, true},
		{"1.0-rc1", "v1.0", 0, false},
		{"1.0", "v1.0-rc1", 0, false},
		{"1.0", "nightly", 0, false},
		{"", "v1.0", 0, false},
	} {
		if o, ok := Compare(c.installed, c.wanted); o != c.order || ok != c.ok {
			t.Errorf("Compare(%q, %q) = %d, %v", c.installed, c.wanted, o, ok)
		}
	}
	for out, want := range map[string]string{
		"chezmoi version v2.75.1, commit abc, built at 2026-01-01": "2.75.1",
		"victoria-metrics-20260101-120000-tags-v1.159.0-0-gabc":    "1.159.0",
		"tool 1.2.0-rc.1\n": "1.2.0-rc.1", "no number": "",
	} {
		if got := inOutputRE.FindString(out); got != want {
			t.Errorf("%q: got %q, want %q", out, got, want)
		}
	}
}

func TestUnpack(t *testing.T) {
	d := t.TempDir()
	plain, out := filepath.Join(d, "p"), filepath.Join(d, "out")
	body := strings.Repeat("program text\n", 5000)
	_ = os.WriteFile(plain, []byte(body), 0o600)
	for tool, ext := range map[string]string{"gzip": "gz", "bzip2": "bz2", "xz": "xz", "zstd": "zst"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Logf("no %s here", tool)
			continue
		}
		b, err := exec.Command(tool, "-c", plain).Output()
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(d, "a_linux_amd64."+ext)
		_ = os.WriteFile(file, b, 0o600)
		err = unpack(file, out)
		if got, _ := os.ReadFile(out); err != nil || string(got) != body {
			t.Errorf("%s: %d bytes, %v", ext, len(got), err)
		}
		_ = os.WriteFile(file, b[:len(b)-6], 0o600)
		if unpack(file, out) == nil {
			t.Errorf("%s: a damaged file was accepted", ext)
		}
	}
}

type member struct {
	name, body string
	mode       int64
}

func writeTar(t *testing.T, path string, ms []member) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z := gzip.NewWriter(f)
	defer z.Close()
	w := tar.NewWriter(z)
	defer w.Close()
	for _, m := range ms {
		_ = w.WriteHeader(&tar.Header{Name: m.name, Mode: m.mode, Size: int64(len(m.body)), Typeflag: tar.TypeReg})
		_, _ = w.Write([]byte(m.body))
	}
}

func TestExtract(t *testing.T) {
	d := t.TempDir()
	tgz, out := filepath.Join(d, "a.tar.gz"), filepath.Join(d, "out")
	writeTar(t, tgz, []member{
		{"x/README", "r", 0o644}, {"x/completions/tool", "completion", 0o644},
		{"../../x/bin/tool", "binary", 0o755}, {"x/bin/tool-helper", "no", 0o755}})
	check := func(archive string, k match.Kind, pattern, want string) {
		t.Helper()
		os.Remove(out)
		_, err := extract(archive, k, []wanted{{pattern, "set srcbin", out}})
		b, _ := os.ReadFile(out)
		if string(b) != want || (err == nil) != (want != "") {
			t.Errorf("%s %s: got %q, %v", filepath.Base(archive), pattern, b, err)
		}
	}
	check(tgz, match.Tar, "tool", "binary")
	check(tgz, match.Tar, "tool-(helper|x)", "no")
	check(tgz, match.Tar, "tool.*", "") // two executables: refuse
	check(tgz, match.Tar, "missing", "")

	if _, err := exec.LookPath("xz"); err == nil {
		if o, err := exec.Command("sh", "-c", "gzip -dc "+tgz+" | xz > "+filepath.Join(d, "a.tar.xz")).CombinedOutput(); err != nil {
			t.Fatalf("%s", o)
		}
		check(filepath.Join(d, "a.tar.xz"), match.Tar, "tool", "binary")
	}
	b, _ := os.ReadFile(tgz)
	_ = os.WriteFile(filepath.Join(d, "cut.tar.gz"), b[:len(b)/2], 0o600)
	check(filepath.Join(d, "cut.tar.gz"), match.Tar, "tool", "")

	zf, _ := os.Create(filepath.Join(d, "a.zip"))
	zw := zip.NewWriter(zf)
	w, _ := zw.Create("alloy-linux-amd64")
	_, _ = w.Write([]byte("zipped"))
	zw.Close()
	zf.Close()
	check(filepath.Join(d, "a.zip"), match.Zip, "alloy-linux-(amd64|x64)", "zipped")
	if _, err := extract(tgz, match.Tar, []wanted{{"missing", "set srcbin", out}}); !strings.Contains(err.Error(), "set srcbin") {
		t.Error(err)
	}

	// Several programs at once, and the ones not asked for.
	many, out2 := filepath.Join(d, "many.tar.gz"), filepath.Join(d, "out2")
	writeTar(t, many, []member{{"a/age", "\x7fELF1", 0o755}, {"a/LICENSE", "l", 0o644}, {"a/age-keygen", "\x7fELF2", 0o755},
		{"a/age-inspect", "\x7fELF3", 0o755}, {"a/libx.so.1", "\x7fELF4", 0o755}, {"a/install.sh", "#!/bin/sh", 0o755}})
	others, err := extract(many, match.Tar, []wanted{{"age-keygen", "", out2}, {"age", "", out}})
	b1, _ := os.ReadFile(out)
	b2, _ := os.ReadFile(out2)
	if err != nil || string(b1) != "\x7fELF1" || string(b2) != "\x7fELF2" || strings.Join(others, " ") != "age-inspect" {
		t.Errorf("%q %q %v %v", b1, b2, others, err)
	}
	if _, err := extract(many, match.Tar, []wanted{{"age", "", out}, {"ag.", "", out2}}); err == nil {
		t.Error("one file used for two programs")
	}
}
