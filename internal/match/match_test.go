package match

import (
	"errors"
	"os"
	"path"
	"strings"
	"testing"
)

func files(t *testing.T, name string) []File {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	var fs []File
	for _, u := range strings.Fields(string(b)) {
		fs = append(fs, File{Name: path.Base(u), URL: u})
	}
	return fs
}

func named(names ...string) []File {
	var fs []File
	for _, n := range names {
		fs = append(fs, File{Name: n, URL: "https://x/" + n})
	}
	return fs
}

var (
	amd  = Platform{"linux", "amd64", "gnu"}
	arm  = Platform{"linux", "arm64", "gnu"}
	musl = Platform{"linux", "amd64", "musl"}
	mac  = Platform{"darwin", "arm64", "gnu"}
	fbsd = Platform{"freebsd", "amd64", "gnu"}
	obsd = Platform{"openbsd", "amd64", "gnu"}
)

func native(k Kind) []Kind { return append([]Kind{k}, BinaryKinds...) }

func TestChooseRealReleases(t *testing.T) {
	cases := []struct {
		label, list, repo string
		p                 Platform
		kinds             []Kind
		regex, want       string
	}{
		{"deb", "chezmoi", "chezmoi", amd, native(Deb), "", "chezmoi_2.75.1_linux_amd64.deb"},
		{"deb arm", "chezmoi", "chezmoi", arm, native(Deb), "", "chezmoi_2.75.1_linux_arm64.deb"},
		{"rpm without linux in name", "chezmoi", "chezmoi", amd, native(RPM), "", "chezmoi-2.75.1-x86_64.rpm"},
		{"pacman", "chezmoi", "chezmoi", amd, native(Pacman), "", "chezmoi_2.75.1_linux_amd64.pkg.tar.zst"},
		{"tar glibc", "chezmoi", "chezmoi", amd, BinaryKinds, "", "chezmoi_2.75.1_linux-glibc_amd64.tar.gz"},
		{"tar musl", "chezmoi", "chezmoi", musl, BinaryKinds, "", "chezmoi_2.75.1_linux-musl_amd64.tar.gz"},
		{"exec", "chezmoi", "chezmoi", amd, []Kind{Exec}, "", "chezmoi-linux-amd64"},
		{"exec musl", "chezmoi", "chezmoi", musl, []Kind{Exec}, "", "chezmoi-linux-amd64-musl"},
		{"vector rpm", "vector", "vector", arm, native(RPM), "", "vector-0.64.0-1.aarch64.rpm"},
		{"netbird not ui", "netbird", "netbird", amd, native(Deb), "", "netbird_0.86.1_linux_amd64.deb"},
		{"package named differently", "cli", "cli", amd, native(Deb), "", "gh_2.108.0_linux_amd64.deb"},
		{"macOS", "chezmoi", "chezmoi", mac, BinaryKinds, "", "chezmoi_2.75.1_darwin_arm64.tar.gz"},
		{"FreeBSD", "chezmoi", "chezmoi", fbsd, BinaryKinds, "", "chezmoi_2.75.1_freebsd_amd64.tar.gz"},
		{"OpenBSD", "chezmoi", "chezmoi", obsd, BinaryKinds, "", "chezmoi_2.75.1_openbsd_amd64.tar.gz"},
		{"file says macos", "neovim", "neovim", mac, BinaryKinds, "", "nvim-macos-arm64.tar.gz"},
		{"file says macOS, zip", "cli", "cli", mac, BinaryKinds, "", "gh_2.108.0_macOS_arm64.zip"},
		{"regex on macOS", "neovim", "neovim", mac, BinaryKinds, `/nvim-{SYSTEM}-{ARCH}\.tar\.gz$`, "nvim-macos-arm64.tar.gz"},
		{"no pacman falls back", "cli", "cli", amd, native(Pacman), "", "gh_2.108.0_linux_amd64.tar.gz"},
		{"client not server", "atuin", "atuin", amd, native(Deb), "", "atuin-x86_64-unknown-linux-gnu.tar.gz"},
		{"capitalised OS", "lazydocker", "lazydocker", amd, native(Deb), "", "lazydocker_0.25.2_Linux_x86_64.tar.gz"},
		{"appimage", "neovim", "neovim", arm, []Kind{AppImage}, "", "nvim-linux-arm64.appimage"},
		{"plain exec with dots", "sh", "sh", amd, native(Deb), "", "shfmt_v3.15.0_linux_amd64"},
		{"regex keeps zip on debian", "alloy", "alloy", amd, native(Deb), `/alloy-{SYSTEM}-{ARCH}\.zip$`, "alloy-linux-amd64.zip"},
		{"regex picks vmutils", "VictoriaMetrics", "VictoriaMetrics", amd, native(Deb), `/vmutils-{SYSTEM}-{ARCH}-v[0-9.]+\.tar\.gz$`, "vmutils-linux-amd64-v1.159.0.tar.gz"},
		{"regex for another kind", "chezmoi", "chezmoi", amd, native(RPM), `_{SYSTEM}_{ARCH}\.deb$`, "chezmoi-2.75.1-x86_64.rpm"},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			f, _, err := Choose(files(t, c.list), Query{Platform: c.p, Names: []string{c.repo}, Kinds: c.kinds, Regex: c.regex})
			if err != nil || f.Name != c.want {
				t.Fatalf("got %q, %v; want %q", f.Name, err, c.want)
			}
		})
	}
}

func TestChooseRefusesToGuess(t *testing.T) {
	_, _, err := Choose(files(t, "VictoriaMetrics"), Query{Platform: amd, Names: []string{"VictoriaMetrics"}, Kinds: BinaryKinds})
	var amb *AmbiguousError
	if !errors.As(err, &amb) || len(amb.Files) < 2 {
		t.Fatalf("want ambiguity, got %v", err)
	}
}

func TestSiblingPackageIsNotUsed(t *testing.T) {
	fs := named("netbird_1.0_linux_amd64.deb", "netbird-ui_1.0_linux_amd64.deb", "netbird-ui_1.0_linux_arm64.deb")
	if f, _, err := Choose(fs, Query{Platform: arm, Names: []string{"netbird"}, Kinds: []Kind{Deb}}); err == nil {
		t.Fatalf("picked %s", f.Name)
	}
}

func TestChooseEdges(t *testing.T) {
	q := func(p Platform, k ...Kind) Query { return Query{Platform: p, Names: []string{"a"}, Kinds: k} }
	for _, c := range []struct {
		label string
		fs    []File
		q     Query
		want  string // empty: must fail
	}{
		{"glibc binary on musl", named("a-linux-amd64-gnu.tar.gz"), q(musl, Tar), ""},
		{"musl binary on glibc", named("a-linux-amd64-musl.tar.gz"), q(amd, Tar), "a-linux-amd64-musl.tar.gz"},
		{"compressions", named("a-linux-amd64.tar.xz", "a-linux-amd64.tar.gz"), q(amd, Tar), "a-linux-amd64.tar.gz"},
		{"signatures", named("a-linux-amd64.sig", "a-linux-amd64.sha256", "a-linux-amd64-sbom"), q(amd, Exec), ""},
		{"compressed program", named("a_0.20.0_linux_amd64.bz2", "a_0.20.0_linux_arm64.bz2", "a_0.20.0_darwin_amd64.bz2", "a_0.20.0_windows_amd64.zip",
			"a-0.20.0.tar.gz", "a-0.20.0.tar.gz.asc", "SHA256SUMS", "a_0.20.0_linux_386.bz2"), q(amd, BinaryKinds...), "a_0.20.0_linux_amd64.bz2"},
		{"plain and compressed", named("a-linux-amd64.gz", "a-linux-amd64", "a-linux-amd64.xz"), q(amd, Exec), "a-linux-amd64"},
		{"compressed twice", named("a-linux-amd64.xz", "a-linux-amd64.gz"), q(amd, Exec), "a-linux-amd64.gz"},
		{"compressed other things", named("a-linux-amd64.1.gz", "a-linux-amd64.sha256.gz", "a-linux-amd64.json.xz"), q(amd, Exec), ""},
		{"other OS", named("a-darwin-amd64.tar.gz", "a-freebsd-amd64.pkg.tar.zst"), q(amd, Pacman, Tar), ""},
		{"forced kind missing", named("a-linux-amd64.tar.gz"), q(amd, Deb), ""},
		{"empty release", nil, q(amd, Deb, Tar), ""},
	} {
		f, _, err := Choose(c.fs, c.q)
		if f.Name != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%s: got %q, %v", c.label, f.Name, err)
		}
	}
	if _, _, err := Choose(named("a-linux-amd64.deb"), Query{Platform: amd, Kinds: []Kind{Deb}, Regex: "nope"}); err == nil {
		t.Error("a regex matching nothing must fail")
	}
}
