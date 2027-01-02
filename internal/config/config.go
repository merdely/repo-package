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
	Repo    string  `toml:"repo"`
	Regex   string  `toml:"regex"`
	SrcBin  string  `toml:"srcbin"`
	Bins    Strings `toml:"bin"`
	PkgName string  `toml:"pkgname"`
	Type    string  `toml:"type"`
	Dest    string  `toml:"dest"`
	// User asks for an install in the login user's ~/.local/bin, without root.
	User          bool   `toml:"user"`
	ReleaseSearch string `toml:"release_search"`
	// DefaultHosts are used when the command line names no hosts.
	DefaultHosts Strings `toml:"default_hosts"`
	// VersionArgs make the program print its version, instead of --version.
	VersionArgs string `toml:"version_args"`
	// Shell commands to run on the host around an upgrade, in order.
	PreUpgrade      Strings `toml:"pre_upgrade"`
	PreUpgradeUser  string  `toml:"pre_upgrade_user"`
	PostUpgrade     Strings `toml:"post_upgrade"`
	PostUpgradeUser string  `toml:"post_upgrade_user"`

	// Host holds settings that differ on one host; Load turns them into hosts.
	Host  map[string]toml.Primitive `toml:"host"`
	hosts map[string]Package
}

// Strings is one string or a list of them.
type Strings []string

// UnmarshalTOML accepts a string or a list of strings. It replaces what was
// there: a host's setting overrides the one of the package.
func (l *Strings) UnmarshalTOML(v any) error {
	*l = nil
	if s, ok := v.(string); ok {
		if s != "" {
			*l = Strings{s}
		}
		return nil
	}
	list, ok := v.([]any)
	for _, e := range list {
		s, isString := e.(string)
		ok = ok && isString
		*l = append(*l, s)
	}
	if !ok {
		return errors.New("must be a string or a list of strings")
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
	if err := c.decodeHosts(md); err != nil {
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

// decodeHosts puts the settings for single hosts on top of their package's.
func (c *Config) decodeHosts(md toml.MetaData) error {
	for name, e := range c.Package {
		// The decoder skips a value that is not a table without an error. A table
		// that only exists through [package.NAME.host.HOST] has no type.
		if k := md.Type("package", name, "host"); k != "" && k != "Hash" {
			return fmt.Errorf("package %q: host must be a table, like [package.%s.host.HOST]", name, name)
		}
		hosts := map[string]Package{}
		for h, p := range e.Host {
			set := func(key string) bool { return md.IsDefined("package", name, "host", h, key) }
			for _, key := range []string{"repo", "release_search", "default_hosts", "host"} {
				if set(key) {
					return fmt.Errorf("package %q, host %q: %s cannot differ per host", name, h, key)
				}
			}
			o := e
			o.Host = nil
			if err := md.PrimitiveDecode(p, &o); err != nil {
				return fmt.Errorf("package %q, host %q: %w", name, h, err)
			}
			// Turning a command off must not require turning off its user too.
			if len(o.PreUpgrade) == 0 && !set("pre_upgrade_user") {
				o.PreUpgradeUser = ""
			}
			if len(o.PostUpgrade) == 0 && !set("post_upgrade_user") {
				o.PostUpgradeUser = ""
			}
			hosts[h] = o
		}
		e.hosts = hosts
		c.Package[name] = e
	}
	return nil
}

func (c *Config) validate() error {
	for name, e := range c.Package {
		if err := e.validate(); err != nil {
			return fmt.Errorf("package %q: %w", name, err)
		}
		if _, _, _, err := splitRepo(entryRepo(name, e)); err != nil {
			return fmt.Errorf("package %q: %w", name, err)
		}
		for h, o := range e.hosts {
			if err := o.validate(); err != nil {
				return fmt.Errorf("package %q, host %q: %w", name, h, err)
			}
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

func (e Package) validate() error {
	p := match.Platform{OS: "linux", Arch: "amd64", Libc: "gnu"}
	for key, pat := range map[string]string{"regex": e.Regex, "srcbin": e.SrcBin, "release_search": e.ReleaseSearch} {
		if _, err := regexp.Compile(match.Expand(pat, p)); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	if e.Type != "" {
		if _, err := match.ParseKind(e.Type); err != nil {
			return err
		}
	}
	if e.User && match.Kind(e.Type).IsPackage() {
		return fmt.Errorf("%s packages need root, so user cannot be true", e.Type)
	}
	if e.Dest != "" && !filepath.IsAbs(e.Dest) {
		return errors.New("dest must be an absolute path")
	}
	for _, h := range []struct {
		key, user string
		commands  Strings
	}{{"pre_upgrade", e.PreUpgradeUser, e.PreUpgrade}, {"post_upgrade", e.PostUpgradeUser, e.PostUpgrade}} {
		if h.user != "" && (len(h.commands) == 0 || !userRE.MatchString(h.user)) {
			return fmt.Errorf("%s_user must be a user name, with %s set too", h.key, h.key)
		}
		for _, cmd := range h.commands {
			if strings.TrimSpace(cmd) == "" {
				return fmt.Errorf("%s has an empty command", h.key)
			}
		}
	}
	for _, h := range e.DefaultHosts {
		if h == "" || strings.HasPrefix(h, "-") || strings.ContainsAny(h, ", \t\n") {
			return fmt.Errorf("default_hosts: bad host name %q; write several as [\"a\", \"b\"]", h)
		}
	}
	seen := map[string]bool{}
	for _, b := range e.Bins {
		if b == "" || b == "." || b == ".." || strings.ContainsAny(b, "/\n") {
			return fmt.Errorf("bin %q must be a file name; use dest for the directory", b)
		}
		if seen[b] {
			return fmt.Errorf("bin has %q twice", b)
		}
		seen[b] = true
	}
	if k := match.Kind(e.Type); len(e.Bins) > 1 && (k == match.Exec || k == match.AppImage) {
		return fmt.Errorf("type %s is a single program, but bin lists several", k)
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
	return Target{Forge: f, Owner: o, Name: n}.with(e), nil
}

func (t Target) with(e Package) Target {
	t.Package, t.Bin, t.Extra = e, t.Name, nil
	if len(e.Bins) > 0 {
		t.Bin, t.Extra = e.Bins[0], e.Bins[1:]
	}
	return t
}

// On returns t with the settings for a host, which is known by any of names.
func (t Target) On(names []string) Target {
	for _, n := range names {
		if o, ok := t.hosts[n]; ok {
			return t.with(o)
		}
	}
	return t
}
