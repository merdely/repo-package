package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"repo-package/internal/config"
	"repo-package/internal/forge"
	"repo-package/internal/match"
)

// The fake ssh runs each script here, with a directory per host standing in
// for its file system and fake package managers that keep a list in "db".
// A fake package file holds just "NAME VERSION".
var fakes = map[string]string{
	"ssh": `
for a; do prev=$last; last=$a; done
case " $* " in
*" -O exit "*) echo "$last exit" >>"$W/log"; exit 0;;
*" -M "*) echo "$last connect" >>"$W/log"
  [ -d "$W/hosts/${last#*@}" ] || { echo "ssh: connect to host ${last#*@} port 22: Connection refused" >&2; exit 255; }; exit 0;;
esac
# Root's login shell may not be POSIX, so every command must start its own sh.
case "$last" in "sh -c '"*) ;; *) echo "command not wrapped in sh" >&2; exit 9;; esac
export R="$W/hosts/${prev#*@}" HOME="$W/hosts/${prev#*@}/home"
script=$(printf '%s\n' "$last" | sed "s#/etc/os-release#$R/os-release#g; s#/usr/local/#$R/usr/local/#g")
PATH="$R/bin:$W/remote:$PATH" exec sh -c "$script"`,
	"remote/id": `cat "$R/uid" 2>/dev/null || echo 0`,
	"remote/su": `echo "su $1 $2 $3 $4" >>"$R/calls"; [ "$1" = - ] && { AS=$2 exec sh -c "$4"; }
[ "$4" = nobody2 ] && { echo "su: user nobody2 does not exist" >&2; exit 1; }
AS=$4 exec sh -c "$6"`,
	"remote/uname": `[ "$1" = -s ] && { cat "$R/os" 2>/dev/null || echo Linux; } || cat "$R/arch"`,
	"remote/ldd":   `cat "$R/ldd" 2>/dev/null || echo "ldd (GNU libc) 2.41"`,
	"deb/dpkg":     `cat "$R/dpkgarch"`,
	"deb/dpkg-query": `for n; do :; done
sed -n "s/^$n /installed /p" "$R/db"`,
	"deb/dpkg-deb": `for f; do :; done; cat "$f"`,
	"deb/apt-get":  `echo "${0##*/} $*" >>"$R/calls"; for f; do :; done; sh "$W/add" "$f"`,
	"rpm/rpm": `for n; do :; done
case "$1" in -qp) cat "$n";; *) [ "$2" = --quiet ] && { grep -q "^$n " "$R/db"; exit; }; sed -n "s/^$n //p" "$R/db";; esac`,
	"rpm/dnf": `echo "${0##*/} $*" >>"$R/calls"; for f; do :; done; sh "$W/add" "$f"`,
	"pacman/pacman": `for n; do :; done
case "$1" in -Qp) cat "$n";; -Q) grep "^$n " "$R/db";; -U) echo "${0##*/} $*" >>"$R/calls"; sh "$W/add" "$n";; esac`,
}

type world struct {
	t         *testing.T
	dir       string
	downloads map[string]int
	assets    []forge.Asset
	bodies    map[string][]byte
	tag       string
}

func (w *world) Release(_ context.Context, _, repo, _ string) (forge.Release, error) {
	if repo == "gone" {
		return forge.Release{}, fmt.Errorf("no such repo")
	}
	return forge.Release{Tag: w.tag, Assets: w.assets}, nil
}

func (w *world) write(name, body string) {
	w.t.Helper()
	p := filepath.Join(w.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(w.dir, name))
	return string(b)
}

func (w *world) asset(name, body string) {
	w.bodies["/"+name] = []byte(body)
	w.assets = append(w.assets, forge.Asset{Name: name, URL: "http://dl.test/" + name,
		SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body)))})
}

func (w *world) host(name, id, like, family, arch, db string) {
	h := "hosts/" + name + "/"
	w.write(h+"os-release", "ID="+id+"\nID_LIKE=\""+like+"\"\n")
	w.write(h+"arch", arch)
	w.write(h+"dpkgarch", map[string]string{"x86_64": "amd64", "aarch64": "arm64"}[arch])
	w.write(h+"db", db)
	for f, body := range fakes {
		if family != "" && strings.HasPrefix(f, family+"/") {
			w.write(h+"bin/"+filepath.Base(f), "#!/bin/sh\n"+body+"\n")
		}
	}
	// Hide real package managers of the machine running the tests.
	if err := os.MkdirAll(filepath.Join(w.dir, h, "usr/local/bin"), 0o755); err != nil {
		w.t.Fatal(err)
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newWorld(t *testing.T) *world {
	w := &world{t: t, dir: t.TempDir(), downloads: map[string]int{}, bodies: map[string][]byte{}, tag: "v2.0.0"}
	w.write("fake/ssh", "#!/bin/sh"+fakes["ssh"]+"\n")
	for f, body := range fakes {
		if strings.HasPrefix(f, "remote/") {
			w.write(f, "#!/bin/sh\n"+body+"\n")
		}
	}
	w.write("add", `read -r n v <"$1"; sed -i "/^$n /d" "$R/db"; echo "$n $v" >>"$R/db"`)
	t.Setenv("W", w.dir)
	t.Setenv("HOME", w.dir)
	t.Setenv("PATH", filepath.Join(w.dir, "fake")+":"+os.Getenv("PATH"))
	old := forge.Client.Transport
	forge.Client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		w.downloads[r.URL.Path]++
		_, _ = rec.Write(w.bodies[r.URL.Path])
		return rec.Result(), nil
	})
	t.Cleanup(func() { forge.Client.Transport = old })

	w.asset("tool_2.0.0_linux_amd64.deb", "tool 2.0.0\n")
	w.asset("tool_2.0.0_linux_arm64.deb", "tool 2.0.0\n")
	w.asset("tool-2.0.0-1.x86_64.rpm", "tool 2.0.0-1\n")
	w.asset("tool_2.0.0_linux_amd64.pkg.tar.zst", "tool 2.0.0-1\n")
	w.asset("tool_2.0.0_linux_amd64.tar.gz", targz("tool", "#!/bin/sh\necho tool version 2.0.0\n"))
	return w
}

// targz makes an archive with a program and more files: name, body, ...
func targz(name, body string, more ...string) string {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	a := tar.NewWriter(z)
	_ = a.WriteHeader(&tar.Header{Name: "dir/" + name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
	_, _ = a.Write([]byte(body))
	for i := 0; i+1 < len(more); i += 2 {
		_ = a.WriteHeader(&tar.Header{Name: "dir/" + more[i], Mode: 0o644, Size: int64(len(more[i+1])), Typeflag: tar.TypeReg})
		_, _ = a.Write([]byte(more[i+1]))
	}
	a.Close()
	z.Close()
	return b.String()
}

func (w *world) run(code int, args ...string) string {
	w.t.Helper()
	var out, errOut bytes.Buffer
	got := run(context.Background(), args, &out, &errOut, func(string) (forge.Forge, error) { return w, nil })
	if got != code {
		w.t.Errorf("%v: exit %d, want %d\n%s%s", args, got, code, &out, &errOut)
	}
	return out.String() + errOut.String()
}

func (w *world) has(out string, lines ...string) {
	w.t.Helper()
	flat := strings.Join(strings.Fields(out), " ")
	for _, l := range lines {
		if !strings.Contains(flat, l) {
			w.t.Errorf("missing %q in:\n%s", l, out)
		}
	}
}

func TestMixedHosts(t *testing.T) {
	w := newWorld(t)
	w.host("deb1", "debian", "", "deb", "x86_64", "")
	w.host("deb2.example.com", "ubuntu", "debian", "deb", "x86_64", "tool 1.5.0\n")
	w.host("deb3", "raspbian", "debian", "deb", "aarch64", "tool 2.0.0-1\n")
	w.host("10.0.0.5", "manjaro", "arch", "pacman", "x86_64", "")
	w.host("fed", "fedora", "", "rpm", "x86_64", "")
	w.host("alp", "alpine", "", "", "x86_64", "")

	out := w.run(1, "--host", "deb1,deb2.example.com", "--host", "deb3", "--host", "down,10.0.0.5", "--host", "fed,alp", "github.com/o/tool")
	w.has(out, "deb1 debian amd64 tool installed 2.0.0 (deb)",
		"deb2.example.com ubuntu amd64 tool updated 1.5.0 -> 2.0.0 (deb)",
		"deb3 raspbian arm64 tool up to date (2.0.0-1)",
		"down - - tool FAILED: ssh: connect to host down port 22: Connection refused",
		"10.0.0.5 manjaro amd64 tool installed 2.0.0-1 (pacman)",
		"fed fedora amd64 tool installed 2.0.0-1 (rpm)",
		"alp alpine amd64 tool installed 2.0.0 (tar) in /usr/local/bin", "6 ok, 1 failed")
	if n := w.downloads["/tool_2.0.0_linux_amd64.deb"]; n != 1 {
		t.Errorf("deb downloaded %d times for two hosts", n)
	}
	if w.downloads["/tool_2.0.0_linux_arm64.deb"] != 0 {
		t.Error("downloaded for a host that is up to date")
	}
	if !strings.Contains(w.read("log"), "root@10.0.0.5 connect") || !strings.Contains(w.read("log"), "root@deb2.example.com exit") {
		t.Errorf("connections:\n%s", w.read("log"))
	}

	w.downloads = map[string]int{}
	w.has(w.run(0, "--host", "deb1,10.0.0.5,fed,alp", "o/tool"), "4 ok, 0 failed", "alp alpine amd64 tool up to date (2.0.0)")
	if len(w.downloads) != 0 {
		t.Errorf("second run downloaded %v", w.downloads)
	}
	w.has(w.run(0, "--force", "--host", "deb1,fed", "o/tool"), "reinstalled 2.0.0 (deb)", "reinstalled 2.0.0-1 (rpm)")
	if !strings.Contains(w.read("hosts/deb1/calls"), "--reinstall") || !strings.Contains(w.read("hosts/fed/calls"), "dnf reinstall") {
		t.Error("force did not use the reinstall modes")
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	w := newWorld(t)
	w.host("a", "debian", "", "deb", "x86_64", "tool 1.0\n")
	w.has(w.run(0, "--test", "--host", "a", "o/tool"), "would replace 1.0 with tool_2.0.0_linux_amd64.deb")
	if len(w.downloads) != 0 || w.read("hosts/a/calls") != "" {
		t.Error("--test was not a dry run")
	}
}

func TestFailuresAreReported(t *testing.T) {
	w := newWorld(t)
	w.host("liar", "debian", "", "deb", "x86_64", "")
	w.write("hosts/liar/bin/apt-get", "#!/bin/sh\nexit 0\n")
	w.host("broken", "debian", "", "deb", "x86_64", "")
	w.write("hosts/broken/bin/apt-get", "#!/bin/sh\necho 'E: Unmet dependencies.' >&2\nexit 100\n")
	w.host("ok", "debian", "", "deb", "x86_64", "")
	w.host("pi32", "debian", "", "deb", "aarch64", "")
	w.write("hosts/pi32/dpkgarch", "armhf")
	out := w.run(1, "--host", "liar,broken,pi32,ok", "o/gone", "o/tool")
	w.has(out, "liar debian amd64 tool FAILED: the package manager reported success, but",
		"broken debian amd64 tool FAILED: E: Unmet dependencies.",
		`pi32 debian - tool FAILED: architecture "armhf" is not supported`,
		"ok debian amd64 tool installed 2.0.0 (deb)", "gone FAILED: o/gone: no such repo", "1 ok, 7 failed")
	w.has(w.run(1, "-r", "--host", "ok", "o/tool"), "debian cannot install rpm packages")

	w.assets[0].SHA256 = "00"
	w.host("fresh", "debian", "", "deb", "x86_64", "")
	w.has(w.run(1, "--host", "fresh", "o/tool"), "checksum mismatch")
	if w.read("hosts/fresh/calls") != "" {
		t.Error("installed a file with a bad checksum")
	}
}

func TestVersionsAndNames(t *testing.T) {
	w := newWorld(t)
	// "tool" is an unrelated newer distro package; the release ships "tl".
	w.assets = nil
	w.asset("tl_2.0.0_linux_amd64.deb", "tl 2.0.0\n")
	w.host("a", "debian", "", "deb", "x86_64", "tool 9.0\n")
	w.has(w.run(0, "--host", "a", "o/tool"), "installed 2.0.0 (deb)")
	w.has(w.run(0, "--host", "a", "o/tool"), "up to date (2.0.0)")
	w.host("b", "debian", "", "deb", "x86_64", "tl 3.0\n")
	w.has(w.run(0, "--host", "b", "o/tool"), "left alone: installed 3.0 is newer")
	w.has(w.run(0, "--force", "--host", "b", "o/tool"), "updated 3.0 -> 2.0.0 (deb)")

	w.write("hosts/b/usr/local/bin/tool", "old")
	w.has(w.run(0, "--force", "--host", "b", "o/tool"), "note: /usr/local/bin/tool also exists")
}

func TestBinaries(t *testing.T) {
	w := newWorld(t)
	w.host("a", "alpine", "", "", "x86_64", "")
	w.write("hosts/a/usr/local/bin/tool", "#!/bin/sh\necho tool 1.0.0\n")
	w.has(w.run(0, "--host", "a", "o/tool"), "updated 1.0.0 -> 2.0.0 (tar)")
	if !strings.Contains(w.read("hosts/a/usr/local/bin/tool"), "2.0.0") {
		t.Error("binary not replaced")
	}
	es, _ := os.ReadDir(filepath.Join(w.dir, "hosts/a/usr/local/bin"))
	if len(es) != 1 {
		t.Errorf("left-over files: %v", es)
	}
	w.host("d", "alpine", "", "", "x86_64", "")
	_ = os.Mkdir(filepath.Join(w.dir, "hosts/d/usr/local/bin/tool"), 0o755)
	w.has(w.run(1, "--host", "d", "o/tool"), "/usr/local/bin/tool is a directory")

	// This machine, without sudo.
	w.has(w.run(0, "--user", "--arch", "amd64", "--stdlib", "gnu", "o/tool"), "installed 2.0.0 (tar)")
	if fi, err := os.Stat(filepath.Join(w.dir, ".local/bin/tool")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("user install: %v %v", fi, err)
	}
}

func TestUserInstallOnRemoteHosts(t *testing.T) {
	w := newWorld(t)
	for _, h := range []string{"a", "b"} {
		w.host(h, "debian", "", "deb", "x86_64", "")
		w.write("hosts/"+h+"/uid", "1000")
	}
	out := w.run(0, "--user", "--host", "a,joe@b", "o/tool")
	w.has(out, "a debian amd64 tool installed 2.0.0 (tar) in "+w.dir+"/hosts/a/home/.local/bin", "2 ok, 0 failed")
	for _, h := range []string{"a", "b"} {
		if !strings.Contains(w.read("hosts/"+h+"/home/.local/bin/tool"), "2.0.0") || w.read("hosts/"+h+"/calls") != "" {
			t.Errorf("%s: not a plain user install", h)
		}
	}
	if l := w.read("log"); !strings.HasPrefix(l, "a connect") || !strings.Contains(l, "joe@b connect") {
		t.Errorf("logins:\n%s", l)
	}
	w.has(w.run(0, "--user", "--host", "a", "o/tool"), "up to date (2.0.0)")
	w.has(w.run(1, "--host", "joe@b", "o/tool"), "joe@b is not root (uid 1000); use --user")
}

func TestUserInConfig(t *testing.T) {
	w := newWorld(t)
	w.write(".config/repo-package/config.toml", "[package.mine]\nrepo = \"o/tool\"\nbin = \"tool\"\nuser = true\ndest = \"/opt/x\"\n")
	w.host("a", "debian", "", "deb", "x86_64", "")

	// Both kinds in one run, each with its own login.
	out := w.run(0, "--host", "a", "mine", "o/other")
	w.has(out, "tool installed 2.0.0 (tar) in "+w.dir+"/hosts/a/home/.local/bin", "other installed 2.0.0 (deb)", "2 ok, 0 failed")
	l := "\n" + w.read("log")
	for _, s := range []string{"\na connect", "\nroot@a connect", "\na exit", "\nroot@a exit"} {
		if strings.Count(l, s) != 1 {
			t.Errorf("want one %q in:\n%s", s, l)
		}
	}
	w.write("log", "")
	w.has(w.run(0, "--host", "a", "mine"), "up to date (2.0.0)")
	if strings.Contains(w.read("log"), "root@") {
		t.Error("logged in as root for a user install")
	}

	w.write("log", "")
	w.host("b", "debian", "", "deb", "x86_64", "")
	w.has(w.run(0, "--no-user", "--host", "b", "mine"), "installed 2.0.0 (deb)")
	if !strings.HasPrefix(w.read("log"), "root@b connect") || w.read("hosts/b/home/.local/bin/tool") != "" {
		t.Error("--no-user did not override the config")
	}
	w.has(w.run(1, "-d", "--host", "b", "mine"), "deb packages need root and cannot be a user install (see --no-user)")
}

func TestDefaultHosts(t *testing.T) {
	w := newWorld(t)
	me, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	w.write(".config/repo-package/config.toml", `
[package.one]
repo = "o/tool"
bin = "tool"
default_hosts = ["a", "b"]
[package.two]
repo = "o/two"
default_hosts = ["b", "c"]
[package.here]
repo = "o/tool"
bin = "tool"
user = true
default_hosts = ["`+me+`", "localhost"]
[package.here.host.localhost]
post_upgrade = "echo ran >'`+w.dir+`/ran'"
`)
	for _, h := range []string{"a", "b", "c"} {
		w.host(h, "debian", "", "deb", "x86_64", "")
	}
	// Each package goes to its own hosts, with one connection per host.
	out := w.run(0, "one", "two")
	w.has(out, "a debian amd64 tool installed", "b debian amd64 tool installed", "b debian amd64 two", "c debian amd64 two", "4 ok, 0 failed")
	if strings.Count(w.read("log"), "root@b connect") != 1 {
		t.Errorf("connections:\n%s", w.read("log"))
	}
	// --host overrides the list.
	w.has(w.run(0, "--host", "c", "one"), "c debian amd64 tool", "1 ok, 0 failed")

	// This machine by its own name: no ssh, and only once.
	w.write("log", "")
	w.write(".local/bin/tool", "#!/bin/sh\necho tool 1.0.0\n")
	local := []string{"--arch", "amd64", "--stdlib", "gnu"}
	w.has(w.run(0, append(local, "here")...), "updated 1.0.0 -> 2.0.0 (tar) in "+w.dir+"/.local/bin", "1 ok, 0 failed")
	if w.read("ran") != "ran\n" {
		t.Error("settings for localhost not used for this machine's own name")
	}
	w.has(w.run(0, append(local, "--host", strings.ToUpper(me)+",localhost", "here")...), "up to date (2.0.0)", "1 ok, 0 failed")
	w.has(w.run(0, append(local, "--user", "--host", "localhost", "one")...), "up to date (2.0.0)", "1 ok, 0 failed")
	if w.read("log") != "" {
		t.Errorf("used ssh for this machine:\n%s", w.read("log"))
	}
	// A user in front asks for ssh.
	w.has(w.run(1, "--host", "root@"+me, "one"), "Connection refused")
}

func TestManPages(t *testing.T) {
	w := newWorld(t)
	page := ".TH TOOL 1\nversion two\n"
	for _, os := range []string{"linux", "darwin", "openbsd"} {
		// A name of its own: "tool" has no man page.
		w.asset("paged_2.0.0_"+os+"_amd64.tar.gz", targz("paged", "#!/bin/sh\necho paged 2.0.0\n",
			"man/paged.1", page, "man/paged.conf.5", ".TH PAGED 5\n"))
	}
	for h, os := range map[string]string{"l": "Linux", "m": "Darwin", "o": "OpenBSD"} {
		w.host(h, "", "", "", "amd64", "")
		w.write("hosts/"+h+"/os", os)
	}
	w.write("hosts/l/usr/local/bin/paged", "#!/bin/sh\necho paged 1.0.0\n")
	w.write("hosts/l/usr/local/share/man/man1/paged.1", ".TH TOOL 1\nversion one\n")
	w.has(w.run(0, "--host", "l,m,o", "o/paged"),
		"updated 1.0.0 -> 2.0.0 (tar) in /usr/local/bin, 2 man pages in /usr/local/share/man",
		"installed 2.0.0 (tar) in /usr/local/bin, 2 man pages in /usr/local/man", "3 ok, 0 failed")
	for h, dir := range map[string]string{"l": "share/man", "m": "share/man", "o": "man"} {
		p := "hosts/" + h + "/usr/local/" + dir + "/man1/paged.1"
		if w.read(p) != page || w.read("hosts/"+h+"/usr/local/"+dir+"/man5/paged.conf.5") == "" {
			t.Errorf("%s: man pages missing or old", h)
		}
		if fi, err := os.Stat(filepath.Join(w.dir, p)); err == nil && fi.Mode().Perm() != 0o644 {
			t.Errorf("%s: mode %v", h, fi.Mode())
		}
	}

	// In the home directory, and where only the user can tell man about it.
	w.write("hosts/l/uid", "1000")
	w.write("hosts/o/uid", "1000")
	out := w.run(0, "--user", "--host", "l,o", "o/paged")
	w.has(out, "2 man pages in "+w.dir+"/hosts/l/home/.local/share/man",
		"export MANPATH="+w.dir+"/hosts/o/home/.local/share/man:")
	if strings.Count(out, "MANPATH") != 1 || w.read("hosts/l/home/.local/share/man/man1/paged.1") != page {
		t.Errorf("user install:\n%s", out)
	}

	// Trouble with man pages does not fail the install.
	w.host("x", "", "", "", "amd64", "")
	w.write("hosts/x/usr/local/share", "a file")
	w.has(w.run(0, "--host", "x", "o/paged"), "installed 2.0.0 (tar) in /usr/local/bin", "man pages not installed in /usr/local/share/man", "1 ok, 0 failed")
	w.host("y", "", "", "", "amd64", "")
	w.has(w.run(0, "--dest", w.dir+"/tools", "--host", "y", "o/paged"), "man pages not installed: "+w.dir+"/tools has no matching man directory")
	w.host("z", "", "", "", "amd64", "")
	if out := w.run(0, "--host", "z", "o/tool"); strings.Contains(out, "man page") {
		t.Errorf("no pages, but:\n%s", out)
	}
}

func TestSeveralPrograms(t *testing.T) {
	w := newWorld(t)
	w.write(".config/repo-package/config.toml", `
[package.age]
repo = "o/age"
bin = ["age", "age-keygen", "age-inspect"]
post_upgrade = 'echo ran >>"$R/hook"'
[package.typo]
repo = "o/age"
bin = ["age", "age-keygne"]
[package.tool]
bin = ["tool", "tool-x"]
repo = "o/tool"
`)
	w.asset("age-v2.0.0-linux-amd64", "a plain program")
	w.asset("age-v2.0.0-linux-amd64.tar.gz", targz("age", "#!/bin/sh\necho v2.0.0\n",
		"age-keygen", "new keygen", "age-inspect", "new inspect", "age-other", "x", "age.1", ".TH AGE 1\n"))
	w.asset("age-v2.0.0-linux-amd64.tar.gz.proof", "proof")
	bin := "/usr/local/bin"
	files := func(h string) string {
		es, _ := os.ReadDir(filepath.Join(w.dir, "hosts", h, bin))
		var n []string
		for _, e := range es {
			n = append(n, e.Name())
		}
		return strings.Join(n, " ")
	}
	for _, h := range []string{"new", "old", "part", "newer", "dir", "bad"} {
		w.host(h, "alpine", "", "", "x86_64", "")
	}
	w.write("hosts/old"+bin+"/age", "#!/bin/sh\necho v1.0.0\n")
	w.write("hosts/old"+bin+"/age-keygen", "old keygen")
	w.write("hosts/part"+bin+"/age", "#!/bin/sh\necho v2.0.0\n")
	w.write("hosts/part"+bin+"/age-keygen", "new keygen")
	w.write("hosts/newer"+bin+"/age", "#!/bin/sh\necho v3.0.0\n")
	_ = os.Mkdir(filepath.Join(w.dir, "hosts/dir"+bin+"/age-keygen"), 0o755)

	w.has(w.run(0, "--test", "--host", "new,old,part", "age"), "would install age-v2.0.0-linux-amd64.tar.gz",
		"would replace 1.0.0", "would add age-inspect from age-v2.0.0-linux-amd64.tar.gz")
	if len(w.downloads) != 0 || files("part") != "age age-keygen" {
		t.Error("--test was not a dry run")
	}
	w.has(w.run(1, "--host", "new,old,part,newer,dir", "age"),
		"installed 2.0.0 (tar) in /usr/local/bin: age, age-keygen, age-inspect, 1 man page in",
		"updated 1.0.0 -> 2.0.0 (tar) in /usr/local/bin: age, age-keygen, age-inspect",
		"added age-inspect (tar) in /usr/local/bin",
		"left alone: installed 3.0.0 is newer", "note: not installed: age-keygen, age-inspect",
		"/usr/local/bin/age-keygen is a directory", "4 ok, 1 failed")
	for _, h := range []string{"new", "old", "part"} {
		if files(h) != "age age-inspect age-keygen" || w.read("hosts/"+h+bin+"/age-keygen") != "new keygen" {
			t.Errorf("%s has %s", h, files(h))
		}
		if fi, err := os.Stat(filepath.Join(w.dir, "hosts", h, bin, "age-keygen")); err != nil || fi.Mode().Perm() != 0o755 {
			t.Errorf("%s: %v %v", h, fi, err)
		}
	}
	if w.read("hosts/old/hook") != "ran\n" || w.read("hosts/part/hook") != "" {
		t.Error("post_upgrade must run for the upgrade only")
	}
	w.downloads = map[string]int{}
	w.has(w.run(0, "--host", "new,old,part", "age"), "up to date (2.0.0)")
	if len(w.downloads) != 0 {
		t.Errorf("downloaded %v", w.downloads)
	}

	// A wrong name changes nothing and shows the right ones.
	w.has(w.run(1, "--host", "bad", "typo"), `0 files in`, `match "age-keygne"; correct bin in the config. Files: dir/age, dir/age-keygen`)
	if files("bad") != "" {
		t.Errorf("bad has %s", files("bad"))
	}
	w.has(w.run(1, "-x", "--host", "bad", "age"), "bin lists several programs, but type executable has only one")

	// A native package decides itself what it contains.
	w.host("deb", "debian", "", "deb", "x86_64", "")
	w.has(w.run(0, "--host", "deb", "tool"), "installed 2.0.0 (deb)")

	// This machine, in the home directory.
	w.has(w.run(0, "--user", "--arch", "amd64", "--stdlib", "gnu", "age"), "installed 2.0.0 (tar)")
	if w.read(".local/bin/age-inspect") != "new inspect" {
		t.Error("user install is incomplete")
	}
}

func TestPostUpgrade(t *testing.T) {
	w := newWorld(t)
	w.write(".config/repo-package/config.toml", `
[package.tool]
repo = "o/tool"
post_upgrade = '''echo "$AS ran $(tool --version) it's" >>"$R/hook"; sleep 20 &'''
post_upgrade_user = "mike"
[package.bad]
repo = "o/tool"
bin = "tool"
post_upgrade = "echo no such service; exit 4"
[package.nouser]
repo = "o/tool"
bin = "tool"
post_upgrade = "true"
post_upgrade_user = "nobody2"
`[1:])
	old := "#!/bin/sh\necho tool 1.0.0\n"
	w.host("a", "alpine", "", "", "x86_64", "")
	w.write("hosts/a/usr/local/bin/tool", old)
	w.host("fresh", "alpine", "", "", "x86_64", "")
	w.host("deb", "debian", "", "deb", "x86_64", "tool 1.0\n")

	w.has(w.run(0, "--test", "--host", "a", "tool"), "would then run: echo")
	if w.read("hosts/a/hook") != "" {
		t.Error("--test ran the command")
	}
	start := time.Now()
	w.has(w.run(0, "--host", "a", "tool"), "updated 1.0.0 -> 2.0.0 (tar)", "note: ran: echo")
	if time.Since(start) > 15*time.Second {
		t.Error("waited for a process the command left behind")
	}
	if got := w.read("hosts/a/hook"); got != "mike ran tool version 2.0.0 it's\n" {
		t.Errorf("command: %q", got)
	}
	if !strings.Contains(w.read("hosts/a/calls"), "su -s /bin/sh - mike") {
		t.Error("did not switch user")
	}
	w.has(w.run(0, "--host", "a", "tool"), "up to date")
	w.has(w.run(0, "--host", "fresh", "tool"), "installed 2.0.0")
	if strings.Count(w.read("hosts/a/hook"), "\n") != 1 || w.read("hosts/fresh/hook") != "" {
		t.Error("ran without an upgrade")
	}
	w.has(w.run(1, "--host", "deb", "bad"), "FAILED: updated 1.0 -> 2.0.0 (deb), but post_upgrade failed: no such service")
	w.has(w.run(1, "--force", "--host", "deb", "nouser"), "post_upgrade failed: su: user nobody2 does not exist")

	// With --user the login user runs it.
	w.write("hosts/a/uid", "1000")
	w.write("hosts/a/home/.local/bin/tool", old)
	w.write("hosts/a/calls", "")
	w.has(w.run(0, "--user", "--host", "a", "tool"), "updated 1.0.0 -> 2.0.0", "note: ran")
	if w.read("hosts/a/calls") != "" {
		t.Error("--user used su")
	}
}

func TestCompressedProgram(t *testing.T) {
	w := newWorld(t)
	w.write(".config/repo-package/config.toml", "[package.restic]\nrepo = \"o/restic\"\nversion_args = \"version\"\n[package.plain]\nrepo = \"o/restic\"\n")
	prog := "#!/bin/sh\n[ \"$*\" = version ] || exit 1\necho restic 2.0.0 compiled with go1.25.1\n"
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte(prog))
	z.Close()
	w.assets = nil
	w.asset("restic_2.0.0_linux_amd64.gz", b.String())
	w.asset("restic_2.0.0_windows_amd64.zip", "zip")
	w.host("a", "alpine", "", "", "x86_64", "")
	w.write("hosts/a/usr/local/bin/restic", strings.Replace(prog, "2.0.0", "1.0.0", 1))
	w.has(w.run(0, "--host", "a", "restic"), "updated 1.0.0 -> 2.0.0 (executable) in /usr/local/bin")
	if w.read("hosts/a/usr/local/bin/restic") != prog {
		t.Error("not unpacked")
	}
	w.has(w.run(0, "--host", "a", "restic"), "up to date (2.0.0)")
	w.has(w.run(0, "--host", "a", "plain"), `"restic --version" shows no version, so this is installed on every run`)
}

func TestCommandsPerHost(t *testing.T) {
	w := newWorld(t)
	me, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	w.write(".config/repo-package/config.toml", `
[package.tool]
repo = "o/tool"
pre_upgrade = ['echo "$AS pre $(tool --version)" >>"$R/hook"']
pre_upgrade_user = "ann"
post_upgrade = ['echo "$AS post1 $(tool --version)" >>"$R/hook"', 'echo "$AS post2" >>"$R/hook"']
post_upgrade_user = "mike"
[package.tool.host.b]
post_upgrade = 'echo "$AS special" >>"$R/hook"'
[package.tool.host.c]
pre_upgrade = ["echo one >>$R/hook", "echo stop here >&2; exit 3", "echo never >>$R/hook"]
pre_upgrade_user = ""
[package.tool.host.d]
post_upgrade = ["echo bad luck >&2; false", "echo never >>$R/hook"]
pre_upgrade = ""
[package.tool.host."`+me+`"]
user = true
post_upgrade = "echo here >'`+w.dir+`/here'"
pre_upgrade = ""
`)
	old := "#!/bin/sh\necho tool 1.0.0\n"
	for _, h := range []string{"a", "b", "c", "d", "fresh", "fail"} {
		w.host(h, "alpine", "", "", "x86_64", "")
		if h != "fresh" {
			w.write("hosts/"+h+"/usr/local/bin/tool", old)
		}
	}
	w.host("deb", "debian", "", "deb", "x86_64", "tool 1.0\n")
	w.write("hosts/fail/bin/mv", "#!/bin/sh\necho disk full >&2; exit 1\n")

	w.has(w.run(0, "--test", "--host", "a", "tool"), "would first run: echo", "would then run: echo \"$AS post1", "would then run: echo \"$AS post2")
	w.has(w.run(1, "--host", "a,root@b,c,d,fresh,fail,deb", "tool"),
		`c alpine amd64 tool FAILED: not upgraded, pre_upgrade failed at "echo stop here >&2; exit 3": stop here`,
		`d alpine amd64 tool FAILED: updated 1.0.0 -> 2.0.0 (tar) in /usr/local/bin, but post_upgrade failed at "echo bad luck >&2; false": bad luck`,
		"fail alpine amd64 tool FAILED: installing tool in /usr/local/bin: disk full", "note: pre_upgrade had already run; post_upgrade did not",
		"4 ok, 3 failed")
	for h, want := range map[string]string{
		"a":     "ann pre tool 1.0.0\nmike post1 tool version 2.0.0\nmike post2\n",
		"b":     "ann pre tool 1.0.0\nmike special\n",
		"c":     "one\n",
		"d":     "",
		"fresh": "",
		"fail":  "ann pre tool 1.0.0\n",
	} {
		if got := w.read("hosts/" + h + "/hook"); got != want {
			t.Errorf("%s: got %q, want %q", h, got, want)
		}
	}
	if got := w.read("hosts/deb/hook"); !strings.HasPrefix(got, "ann pre") || !strings.HasSuffix(got, "mike post2\n") {
		t.Errorf("deb: got %q", got)
	}
	if w.read("hosts/c/usr/local/bin/tool") != old {
		t.Error("upgraded although pre_upgrade failed")
	}
	w.has(w.run(0, "--host", "a,b", "tool"), "up to date", "2 ok")

	// This machine goes by its own name too.
	w.write(".local/bin/tool", old)
	w.has(w.run(0, "--arch", "amd64", "--stdlib", "gnu", "tool"), "updated 1.0.0 -> 2.0.0 (tar) in "+w.dir+"/.local/bin")
	if w.read("here") != "here\n" {
		t.Error("settings for this machine were not used")
	}
}

func TestOtherSystems(t *testing.T) {
	w := newWorld(t)
	w.write(".config/repo-package/config.toml", "[package.tool]\nrepo = \"o/tool\"\npost_upgrade = 'echo \"$AS\" >>\"$R/hook\"'\npost_upgrade_user = \"mike\"\n")
	for _, c := range [][3]string{{"mac", "Darwin", "arm64"}, {"fbsd", "FreeBSD", "amd64"}, {"obsd", "OpenBSD", "amd64"}} {
		name := "tool_2.0.0_" + strings.ToLower(c[1]) + "_" + c[2] + ".tar.gz"
		w.asset(name, targz("tool", "#!/bin/sh\necho tool "+name+" 2.0.0\n"))
		w.host(c[0], "", "", "", c[2], "")
		w.write("hosts/"+c[0]+"/os", c[1])
		w.write("hosts/"+c[0]+"/usr/local/bin/tool", "#!/bin/sh\necho tool 1.0.0\n")
		w.has(w.run(0, "--host", c[0], "tool"), "updated 1.0.0 -> 2.0.0 (tar) in /usr/local/bin")
		if got := w.read("hosts/" + c[0] + "/usr/local/bin/tool"); !strings.Contains(got, name) {
			t.Errorf("%s got the wrong file: %s", c[0], got)
		}
		if got := w.read("hosts/" + c[0] + "/hook"); got != "mike\n" {
			t.Errorf("%s: post_upgrade: %q", c[0], got)
		}
	}
}

// The documents must keep up with the program and with each other.
func TestDocuments(t *testing.T) {
	docs := map[string]string{}
	for _, f := range []string{"README.md", "config.example.toml", "repo-package.1", "repo-package.5"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		docs[f] = string(b)
	}
	need := func(file, what, pattern string) {
		if !regexp.MustCompile(`(?m)` + pattern).MatchString(docs[file]) {
			t.Errorf("%s does not explain %s", file, what)
		}
	}
	options := regexp.MustCompile(`(?m)(?:^ +|, +)(--?[a-z-]+)`).FindAllStringSubmatch(usage, -1)
	if len(options) < 20 {
		t.Errorf("found only %d options", len(options))
	}
	for _, o := range options {
		need("repo-package.1", o[1], `^\.B.*`+regexp.QuoteMeta(strings.ReplaceAll(o[1], "-", `\-`))+`\b`)
		need("README.md", o[1], "^\\|.*`"+o[1]+"[ `].*\\|")
	}
	for _, v := range []any{config.Package{}, config.Host{}} {
		for i := range reflect.TypeOf(v).NumField() {
			s := reflect.TypeOf(v).Field(i).Tag.Get("toml")
			if s == "" {
				continue
			}
			need("repo-package.5", s, `^\.B `+s+`$`)
			need("README.md", s, "^\\| `"+s+"` \\|")
			if s == "host" {
				need("config.example.toml", s, `^# \[package\.NAME\.host\.HOST\]`)
			} else {
				need("config.example.toml", s, `^# `+s+` +=`)
			}
		}
	}
	for _, k := range append([]match.Kind{match.Deb, match.RPM, match.Pacman}, match.BinaryKinds...) {
		need("repo-package.5", "type "+string(k), `^\.B `+string(k)+`$`)
		need("README.md", "type "+string(k), "^(The types are|type for).*`"+string(k)+"`")
		need("config.example.toml", "type "+string(k), `^# .*\b`+string(k)+`\b`)
	}

	// Every example must be a valid config.
	examples := regexp.MustCompile(`(?m)^    \[(?:.*\n(?:    .*\n|\n    )*)`).FindAllString(docs["README.md"], -1)
	unescape := strings.NewReplacer(`\(dq`, `"`, `\(aq`, `'`, `\-`, `-`, `\e`, `\`)
	for _, m := range regexp.MustCompile(`(?s)\.nf\n(.*?)\.fi`).FindAllStringSubmatch(docs["repo-package.5"], -1) {
		examples = append(examples, unescape.Replace(m[1]))
	}
	if len(examples) < 11 {
		t.Errorf("found only %d examples", len(examples))
	}
	for _, e := range examples {
		file := filepath.Join(t.TempDir(), "c.toml")
		if err := os.WriteFile(file, []byte(e), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := config.Load(file, true); err != nil {
			t.Errorf("%v in this example:\n%s", err, e)
		}
	}
}

func TestUsageErrors(t *testing.T) {
	w := newWorld(t)
	for _, args := range [][]string{
		{}, {"--nope", "a/b"}, {"--host", "", "a/b"}, {"--host"}, {"-d", "-r", "a/b"}, {"--user", "-d", "a/b"}, {"--user", "--no-user", "a/b"}, {"--package", "a/b"},
		{"--arch", "vax", "a/b"}, {"--dest", "bin", "a/b"}, {"-c", "/nonexistent", "a/b"}, {"a//b"},
	} {
		w.run(2, args...)
	}
	w.has(w.run(0, "--help"), "usage: repo-package")
	w.has(w.run(0, "--version"), "repo-package "+version)
	if o, err := parse([]string{"a/b", "--host", "h1,h2", "--host", "h2,h3", "c/d", "-d"}); err != nil ||
		o.hosts.String() != "h1,h2,h3" || o.packages.String() != "a/b,c/d" || o.kind != "deb" {
		t.Errorf("%+v %v", o, err)
	}
}
