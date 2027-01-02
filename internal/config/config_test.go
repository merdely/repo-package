package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, s string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p, true)
}

func TestResolve(t *testing.T) {
	c, err := load(t, `
[package.neovim]
bin = "nvim"
[package.shfmt]
repo = "mvdan/sh"
bin = "shfmt"
[package.vmagent]
repo = "VictoriaMetrics/VictoriaMetrics"
[package.vmauth]
repo = "VictoriaMetrics/VictoriaMetrics"
`)
	if err != nil {
		t.Fatal(err)
	}
	for arg, want := range map[string]string{
		"neovim":                                 "github.com neovim/neovim nvim",
		"neovim/neovim":                          "github.com neovim/neovim nvim",
		"mvdan/sh":                               "github.com mvdan/sh shfmt",
		"vmagent":                                "github.com VictoriaMetrics/VictoriaMetrics VictoriaMetrics",
		"github.com/twpayne/chezmoi":             "github.com twpayne/chezmoi chezmoi",
		"https://github.com/twpayne/chezmoi/":    "github.com twpayne/chezmoi chezmoi",
		"https://github.com/twpayne/chezmoi.git": "github.com twpayne/chezmoi chezmoi",
		"git.example.com:3000/a/b":               "git.example.com:3000 a/b b",
		"codeberg.org/a/b":                       "codeberg.org a/b b",
	} {
		g, err := c.Resolve(arg)
		if got := g.Forge + " " + g.Slug() + " " + g.Bin; err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", arg, got, err, want)
		}
	}
	for _, bad := range []string{"", "a//b", "github.com/a", "a/b/c/d", "a:1/b", "h:x/a/b", "a/b c", "../x", "a/-x", "a/$(id)"} {
		if g, err := c.Resolve(bad); err == nil {
			t.Errorf("%q accepted as %+v", bad, g)
		}
	}
	if _, err := c.Resolve("VictoriaMetrics/VictoriaMetrics"); err == nil || !strings.Contains(err.Error(), "vmagent, vmauth") {
		t.Errorf("shared repo: %v", err)
	}
}

func TestHostSettings(t *testing.T) {
	c, err := load(t, `
[package.a]
repo = "o/a"
bin = ["a", "b"]
dest = "/opt/bin"
post_upgrade = ["one", "two"]
post_upgrade_user = "mike"
[package.a.host.h]
post_upgrade = "three"
[package.a.host."i.example.com"]
bin = "c"
post_upgrade = ""
user = true
`)
	if err != nil {
		t.Fatal(err)
	}
	g, err := c.Resolve("o/a")
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]string{
		"other":         "a [b] /opt/bin [one two] mike false",
		"h":             "a [b] /opt/bin [three] mike false",
		"i.example.com": "c [] /opt/bin []  true",
	} {
		x := g.On([]string{"me@" + host, host})
		if got := fmt.Sprint(x.Bin, " ", x.Extra, " ", x.Dest, " ", x.PostUpgrade, " ", x.PostUpgradeUser, " ", x.User); got != want || x.Slug() != "o/a" {
			t.Errorf("%s: got %q, want %q", host, got, want)
		}
	}
}

func TestLoadRejects(t *testing.T) {
	for _, s := range []string{
		"[package.a]\nregx = 'x'", "[package.a]\ntype = 'msi'", "[package.a]\nregex = '('",
		"[package.a]\ndest = 'bin'", "[package.a]\nbin = 'x/y'", "[package.a]\nbin = ['x', 'y/z']", "[package.a]\nbin = ['x', 'x']", "[package.a]\nbin = ['x', '']",
		"[package.a]\nbin = ['x', '..']", "[package.a]\nbin = 3", "[package.a]\nuser = 'yes'", "[package.a]\nuser = true\ntype = 'deb'", "[package.a]\nbin = ['x', 3]", "[package.a]\ntype = 'appimage'\nbin = ['x', 'y']", "[package.a]\npost_upgrade_user = 'mike'", "[package.a]\npost_upgrade = 'x'\npost_upgrade_user = '-c id'", "[host.h]\narch = 'vax'", "nonsense",
		"[package.a]\npost_upgrade = ['x', '']", "[package.a]\npost_upgrade = ['x', 3]", "[package.a]\npre_upgrade_user = 'mike'",
		"[package.a.host.h]\nrepo = 'b/c'", "[package.a.host.h]\nrelease_search = 'x'", "[package.a.host.h]\nregx = 'x'", "[package.a.host.h]\ndest = 'x'",
		"[package.a.host.h.host.i]\nbin = 'x'", "[package.a]\nhost = 'x'",
		"[package.a]\ndefault_hosts = 'x,y'", "[package.a]\ndefault_hosts = ['-x']", "[package.a.host.h]\ndefault_hosts = 'x'",
	} {
		if _, err := load(t, s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	missing := filepath.Join(t.TempDir(), "none")
	if _, err := Load(missing, false); err != nil {
		t.Errorf("optional missing file: %v", err)
	}
	if _, err := Load(missing, true); err == nil {
		t.Error("required missing file accepted")
	}
}

func TestExampleLoads(t *testing.T) {
	c, err := Load("../../config.example.toml", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Package) != 19 {
		t.Errorf("got %d packages, want 19", len(c.Package))
	}
	g, err := c.Resolve("vlogscli")
	if err != nil || g.Slug() != "VictoriaMetrics/VictoriaLogs" || g.Bin != "vlogscli-prod" {
		t.Errorf("%+v %v", g, err)
	}
	g, err = c.Resolve("FiloSottile/age")
	if err != nil || g.Bin != "age" || strings.Join(g.Extra, " ") != "age-keygen age-inspect" {
		t.Errorf("%+v %v", g, err)
	}
}
