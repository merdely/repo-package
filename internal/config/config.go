// Package config reads the TOML configuration and resolves package names.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"repo-package/internal/match"
)

// Package holds the settings for one package entry.
type Package struct {
	Repo    string `toml:"repo"`
	Regex   string `toml:"regex"`
	SrcBin  string `toml:"srcbin"`
	Bins    Names  `toml:"bin"`
	PkgName string `toml:"pkgname"`
	Type    string `toml:"type"`
	Dest    string `toml:"dest"`
	// User asks for an install in the login user's ~/.local/bin, without root.
	User          bool   `toml:"user"`
	ReleaseSearch string `toml:"release_search"`
	// PostUpgrade is a shell command to run on the host after an upgrade.
	PostUpgrade     string `toml:"post_upgrade"`
	PostUpgradeUser string `toml:"post_upgrade_user"`
}

// Names is one name or a list of them.
type Names []string

// UnmarshalTOML accepts a string or a list of strings.
func (n *Names) UnmarshalTOML(v any) error {
	if s, ok := v.(string); ok {
		if s != "" {
			*n = Names{s}
		}
		return nil
	}
	l, ok := v.([]any)
	for _, e := range l {
		s, isString := e.(string)
		ok = ok && isString
		*n = append(*n, s)
	}
	if !ok {
		return errors.New("bin must be a name or a list of names")
	}
	return nil
}

// Host holds overrides for one host.
type Host struct {
	Arch   string `toml:"arch"`
	Stdlib string `toml:"stdlib"`
}

// Config is the whole file.
type Config struct {
	Package map[string]Package `toml:"package"`
	Host    map[string]Host    `toml:"host"`
}

// Target is a package request with its settings applied.
type Target struct {
	Forge, Owner, Name string
	Bin                string   // the main program; its version counts
	Extra              []string // more programs from the same archive
	Package
}

// Slug returns owner/name.
func (t Target) Slug() string { return t.Owner + "/" + t.Name }

// Load reads path. A missing file is fine unless required is set.
func Load(path string, required bool) (*Config, error) {
	c := &Config{}
	md, err := toml.DecodeFile(path, c)
	if errors.Is(err, fs.ErrNotExist) && !required {
		return c, nil
	}
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		return nil, fmt.Errorf("config %s: unknown setting %q", path, extra[0].String())
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return c, nil
}

func (c *Config) validate() error {
	p := match.Platform{OS: "linux", Arch: "amd64", Libc: "gnu"}
	for name, e := range c.Package {
		for key, pat := range map[string]string{"regex": e.Regex, "srcbin": e.SrcBin, "release_search": e.ReleaseSearch} {
			if _, err := regexp.Compile(match.Expand(pat, p)); err != nil {
				return fmt.Errorf("package %q: %s: %w", name, key, err)
			}
		}
		if e.Type != "" {
			if _, err := match.ParseKind(e.Type); err != nil {
				return fmt.Errorf("package %q: %w", name, err)
			}
		}
		if e.User && match.Kind(e.Type).IsPackage() {
			return fmt.Errorf("package %q: %s packages need root, so user cannot be true", name, e.Type)
		}
		if e.Dest != "" && !filepath.IsAbs(e.Dest) {
			return fmt.Errorf("package %q: dest must be an absolute path", name)
		}
		if e.PostUpgradeUser != "" && (e.PostUpgrade == "" || !userRE.MatchString(e.PostUpgradeUser)) {
			return fmt.Errorf("package %q: post_upgrade_user must be a user name, with post_upgrade set too", name)
		}
		seen := map[string]bool{}
		for _, b := range e.Bins {
			if b == "" || b == "." || b == ".." || strings.ContainsAny(b, "/\n") {
				return fmt.Errorf("package %q: bin %q must be a file name; use dest for the directory", name, b)
			}
			if seen[b] {
				return fmt.Errorf("package %q: bin has %q twice", name, b)
			}
			seen[b] = true
		}
		if k := match.Kind(e.Type); len(e.Bins) > 1 && (k == match.Exec || k == match.AppImage) {
			return fmt.Errorf("package %q: type %s is a single program, but bin lists several", name, k)
		}
		if _, _, _, err := splitRepo(entryRepo(name, e)); err != nil {
			return fmt.Errorf("package %q: %w", name, err)
		}
	}
	for name, h := range c.Host {
		if h.Arch != "" {
			if _, err := match.ParseArch(h.Arch); err != nil {
				return fmt.Errorf("host %q: %w", name, err)
			}
		}
		if h.Stdlib != "" {
			if _, err := match.ParseLibc(h.Stdlib); err != nil {
				return fmt.Errorf("host %q: %w", name, err)
			}
		}
	}
	return nil
}

func entryRepo(name string, e Package) string {
	if e.Repo != "" {
		return e.Repo
	}
	return name
}

var (
	partRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	userRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	portRE = regexp.MustCompile(`:[0-9]+$`)
)

// splitRepo understands NAME, OWNER/NAME, HOST/OWNER/NAME and https:// URLs.
func splitRepo(s string) (forge, owner, name string, err error) {
	r := strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	parts := strings.Split(strings.TrimSuffix(strings.TrimSuffix(r, "/"), ".git"), "/")
	for i, p := range parts {
		if i == 0 && len(parts) == 3 {
			p = portRE.ReplaceAllString(p, "") // git.example.com:3000
		}
		if !partRE.MatchString(p) {
			return "", "", "", fmt.Errorf("cannot understand repo %q (use github.com/owner/repo or owner/repo)", s)
		}
	}
	switch {
	case len(parts) == 1:
		return "github.com", parts[0], parts[0], nil
	case len(parts) == 2 && !strings.Contains(parts[0], "."):
		return "github.com", parts[0], parts[1], nil
	case len(parts) == 3:
		return strings.TrimPrefix(strings.ToLower(parts[0]), "www."), parts[1], parts[2], nil
	}
	return "", "", "", fmt.Errorf("cannot understand repo %q (use github.com/owner/repo or owner/repo)", s)
}

// Resolve turns a command line package into a Target with its settings.
func (c *Config) Resolve(arg string) (Target, error) {
	if e, ok := c.Package[arg]; ok {
		return newTarget(entryRepo(arg, e), e)
	}
	t, err := newTarget(arg, Package{})
	if err != nil {
		return Target{}, err
	}
	var same []string
	for name, e := range c.Package {
		f, o, n, err := splitRepo(entryRepo(name, e))
		if err == nil && f == t.Forge && strings.EqualFold(o, t.Owner) && strings.EqualFold(n, t.Name) {
			if strings.EqualFold(name, t.Name) {
				return newTarget(arg, e) // the entry named after the repo is the main one
			}
			same = append(same, name)
		}
	}
	switch len(same) {
	case 0:
		return t, nil
	case 1:
		return newTarget(arg, c.Package[same[0]])
	}
	sort.Strings(same)
	return Target{}, fmt.Errorf("%s has several config entries; use one of these names: %s", arg, strings.Join(same, ", "))
}

func newTarget(repo string, e Package) (Target, error) {
	f, o, n, err := splitRepo(repo)
	if err != nil {
		return Target{}, err
	}
	t := Target{Forge: f, Owner: o, Name: n, Package: e, Bin: n}
	if len(e.Bins) > 0 {
		t.Bin, t.Extra = e.Bins[0], e.Bins[1:]
	}
	return t, nil
}
