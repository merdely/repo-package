// Command repo-package installs programs from the releases of git repos,
// here or on other machines over ssh.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"repo-package/internal/config"
	"repo-package/internal/forge"
	"repo-package/internal/host"
	"repo-package/internal/install"
	"repo-package/internal/match"
)

const usage = `usage: repo-package [options] [--host HOST[,HOST...]] REPO...

Installs the latest release of REPO: the host's own package type (deb, rpm or
pacman) when the release has one, otherwise a binary. REPO is github.com/owner/repo,
owner/repo (GitHub) or a name from the config. Codeberg and any Gitea or Forgejo
site work too: codeberg.org/owner/repo, git.example.com/owner/repo.

  --host HOSTS       install on these hosts as root over ssh; repeatable
                     (default: default_hosts in the config, or this machine, using sudo)
  --force            download and install even when up to date or newer
  --test             print what would happen, change nothing
  --dest DIR         directory for binaries (default /usr/local/bin)
  --user             no root: log in as your usual ssh user (or USER@HOST) and put
                     a binary in that user's ~/.local/bin
  --no-user          install as root even if the config says user = true
  --arch ARCH        use amd64 or arm64 instead of detecting it
  --stdlib LIB       use gnu or musl instead of detecting it
  -c, --config FILE  config file (default ~/.config/repo-package/config.toml)
  -v, --verbose      show the output of the commands that are run
      --version      print the version
  -h, --help         this text

Use one type of file only:
  -d, --deb    -r, --rpm    -p, --pacman
  -t, --tar    -z, --zip    -x, --executable    -a, --appimage

The manual pages repo-package(1) and repo-package(5) explain more; the second one is
about the config file.

GITHUB_TOKEN, when set, raises GitHub's limit on requests.
Exit status: 0 all good, 1 something failed, 2 bad usage or config.
`

type list []string

func (l *list) String() string { return strings.Join(*l, ",") }

func (l *list) Set(s string) error {
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			*l = append(*l, v)
		}
	}
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, forge.New)
	stop()
	os.Exit(code)
}

type options struct {
	hosts, packages                             list // no hosts: not given
	force, test, user, noUser, verbose, version bool
	dest, arch, libc, config                    string
	kind                                        match.Kind
}

func parse(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("repo-package", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Var(&o.hosts, "host", "")
	fs.Var(&o.hosts, "hosts", "")
	fs.BoolVar(&o.force, "force", false, "")
	fs.BoolVar(&o.test, "test", false, "")
	fs.BoolVar(&o.user, "user", false, "")
	fs.BoolVar(&o.noUser, "no-user", false, "")
	fs.BoolVar(&o.verbose, "v", false, "")
	fs.BoolVar(&o.verbose, "verbose", false, "")
	fs.BoolVar(&o.version, "version", false, "")
	fs.StringVar(&o.dest, "dest", "", "")
	fs.StringVar(&o.arch, "arch", "", "")
	fs.StringVar(&o.libc, "stdlib", "", "")
	fs.StringVar(&o.config, "c", "", "")
	fs.StringVar(&o.config, "config", "", "")
	for short, k := range map[string]match.Kind{"d": match.Deb, "r": match.RPM, "p": match.Pacman,
		"t": match.Tar, "z": match.Zip, "x": match.Exec, "a": match.AppImage} {
		set := func(string) error {
			if o.kind != "" && o.kind != k {
				return fmt.Errorf("only one file type can be given")
			}
			o.kind = k
			return nil
		}
		fs.BoolFunc(short, "", set)
		fs.BoolFunc(string(k), "", set)
	}
	// Options may follow package names.
	for {
		if err := fs.Parse(args); err != nil {
			return o, err
		}
		if fs.NArg() == 0 {
			break
		}
		if err := o.packages.Set(fs.Arg(0)); err != nil {
			return o, err
		}
		args = fs.Args()[1:]
	}

	if o.version {
		return o, nil
	}
	if len(o.packages) == 0 {
		return o, errors.New("no package given")
	}
	hostGiven := false
	fs.Visit(func(f *flag.Flag) { hostGiven = hostGiven || f.Name == "host" || f.Name == "hosts" })
	if hostGiven && len(o.hosts) == 0 {
		return o, errors.New("--host is empty") // an unset variable must not mean this machine
	}
	o.hosts, o.packages = unique(o.hosts), unique(o.packages)
	if o.arch != "" {
		if _, err := match.ParseArch(o.arch); err != nil {
			return o, err
		}
	}
	if o.libc != "" {
		if _, err := match.ParseLibc(o.libc); err != nil {
			return o, err
		}
	}
	if o.dest != "" && !filepath.IsAbs(o.dest) {
		return o, errors.New("--dest must be an absolute path")
	}
	if o.user && o.noUser {
		return o, errors.New("--user and --no-user exclude each other")
	}
	if o.user && o.kind.IsPackage() {
		return o, fmt.Errorf("--user cannot install %s packages", o.kind)
	}
	return o, nil
}

func unique(in list) list {
	seen := map[string]bool{}
	var out list
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// login is a connection to a host, as root or as the user.
type login struct {
	h    *host.Host
	info host.Info
	err  error
}

type item struct {
	target config.Target
	hosts  map[string]bool // by hostKey
	rel    forge.Release
	err    error
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, newForge func(string) (forge.Forge, error)) int {
	bad := func(err error) int {
		fmt.Fprintln(stderr, "repo-package:", err)
		return 2
	}
	o, err := parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if err != nil {
		return bad(fmt.Errorf("%w (see --help)", err))
	}
	if o.version {
		fmt.Fprintln(stdout, "repo-package", version)
		return 0
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return bad(err)
	}
	file := o.config
	if file == "" {
		file = filepath.Join(home, ".config", "repo-package", "config.toml")
	}
	cfg, err := config.Load(file, o.config != "")
	if err != nil {
		return bad(err)
	}

	// Check every package before touching any host.
	var items []item
	var hosts list // all hosts of all packages, as first named
	known := map[string]bool{}
	var forges []forge.Forge
	for _, p := range o.packages {
		t, err := cfg.Resolve(p)
		if err != nil {
			return bad(err)
		}
		f, err := newForge(t.Forge)
		if err != nil {
			return bad(fmt.Errorf("%s: %w", p, err))
		}
		want := o.hosts
		if want == nil {
			want = list(t.DefaultHosts)
		}
		if len(want) == 0 {
			want = list{host.Local}
		}
		on := map[string]bool{}
		for _, h := range want {
			k := hostKey(h)
			on[k] = true
			if !known[k] {
				known[k] = true
				hosts = append(hosts, h)
			}
		}
		items, forges = append(items, item{target: t, hosts: on}), append(forges, f)
	}
	// A short path: ssh sockets have a length limit.
	dir, err := os.MkdirTemp("/tmp", "repo-package-")
	if err != nil {
		return bad(err)
	}
	defer os.RemoveAll(dir)

	for i := range items {
		it := &items[i]
		it.rel, it.err = forges[i].Release(ctx, it.target.Owner, it.target.Name, it.target.ReleaseSearch)
		if it.err != nil {
			it.err = fmt.Errorf("%s: %w", it.target.Slug(), it.err)
			continue
		}
		fmt.Fprintf(stdout, "%s: latest is %s\n", it.target.Slug(), it.rel.Tag)
	}

	in := &install.Installer{Dir: dir, Kind: o.kind, Dest: o.dest, Force: o.force, Test: o.test}
	width := 0
	for _, h := range hosts {
		width = max(width, len(h))
	}
	good, failed := 0, 0
	for _, name := range hosts {
		if ctx.Err() != nil {
			break
		}
		// Root and user installs log in differently, so each has its own connection,
		// made when the first package needs it.
		logins := map[bool]*login{}
		names := hostNames(name)
		for _, it := range items {
			if !it.hosts[hostKey(name)] {
				continue
			}
			it.target = it.target.On(names)
			it.target.User = (it.target.User || o.user) && !o.noUser
			l := logins[it.target.User]
			if l == nil {
				l = &login{}
				logins[it.target.User] = l
				if l.h, l.err = host.Open(ctx, name, dir, it.target.User); l.err == nil {
					if o.verbose {
						l.h.Verbose = stderr
					}
					l.info, l.err = l.h.Probe(ctx, overrides(o, cfg, name))
				}
			}
			var res install.Result
			err := l.err
			if err == nil {
				err = it.err
			}
			if err == nil {
				res, err = in.Install(ctx, l.h, l.info, it.target, it.rel)
			}
			text := res.Text
			if err != nil {
				failed++
				text = "FAILED: " + err.Error()
			} else {
				good++
			}
			fmt.Fprintf(stdout, "%-*s  %-8s %-6s %s  %s\n", width, name,
				dash(l.info.Distro), dash(l.info.Platform.Arch), it.target.Bin, text)
			for _, n := range res.Notes {
				fmt.Fprintf(stdout, "%-*s  note: %s\n", width, "", n)
			}
		}
		for _, l := range logins {
			if l.h != nil {
				l.h.Close()
			}
		}
	}
	fmt.Fprintf(stdout, "%d ok, %d failed\n", good, failed)
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "repo-package: interrupted")
		return 1
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// hostNames lists the names the config may use for a host: as given to --host,
// then without the user. This machine goes by any of its names.
func hostNames(name string) []string {
	names := []string{name}
	if i := strings.LastIndex(name, "@"); i >= 0 {
		names = append(names, name[i+1:])
	}
	if host.IsSelf(name) {
		names = append(append(names, host.SelfNames()...), host.Local)
	}
	return names
}

// hostKey is the same for all names of this machine, so that it is used once.
func hostKey(name string) string {
	if host.IsSelf(name) {
		return host.Local
	}
	return name
}

// overrides combines the config's host entry with the command line, which wins.
func overrides(o options, cfg *config.Config, name string) host.Overrides {
	var c config.Host
	for _, n := range hostNames(name) {
		var ok bool
		if c, ok = cfg.Host[n]; ok {
			break
		}
	}
	v := host.Overrides{Arch: c.Arch, Libc: c.Stdlib}
	if o.arch != "" {
		v.Arch = o.arch
	}
	if o.libc != "" {
		v.Libc = o.libc
	}
	return v
}
