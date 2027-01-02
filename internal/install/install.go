// Package install brings one package on one host up to date.
package install

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"repo-package/internal/config"
	"repo-package/internal/forge"
	"repo-package/internal/host"
	"repo-package/internal/match"
)

// DefaultDest is where binaries go unless told otherwise.
const DefaultDest = "/usr/local/bin"

// Installer holds the options of a run and the files downloaded so far.
type Installer struct {
	Dir   string     // private local directory
	Kind  match.Kind // forced kind, or empty
	Dest  string     // forced directory for binaries, or empty
	Force bool
	Test  bool

	files map[string]string // URL to local path
	told  map[string]bool   // URLs whose other programs were mentioned
	n     int
}

// Result describes what happened when there was no error.
type Result struct {
	Text  string
	Notes []string
}

type job struct {
	*Installer
	ctx     context.Context
	h       *host.Host
	t       config.Target
	asset   forge.Asset
	kind    match.Kind
	version string // release tag
	upgrade bool   // an installed version was, or would be, replaced
	preRan  bool   // pre_upgrade did its work
	notes   []string
}

// Install brings t on h to release rel.
func (in *Installer) Install(ctx context.Context, h *host.Host, info host.Info, t config.Target, rel forge.Release) (Result, error) {
	forced := in.Kind
	if forced == "" && t.Type != "" {
		k, err := match.ParseKind(t.Type)
		if err != nil {
			return Result{}, err
		}
		forced = k
	}
	var kinds []match.Kind
	switch {
	case forced.IsPackage() && t.User:
		return Result{}, fmt.Errorf("%s packages need root and cannot be a user install (see --no-user)", forced)
	case forced.IsPackage() && forced != info.Native:
		return Result{}, fmt.Errorf("%s cannot install %s packages", info.Distro, forced)
	case forced != "":
		kinds = []match.Kind{forced}
	case info.Native != "" && !t.User:
		kinds = append([]match.Kind{info.Native}, match.BinaryKinds...)
	default:
		kinds = match.BinaryKinds
	}
	if len(t.Extra) > 0 {
		// Only archives hold several programs.
		kinds = slices.DeleteFunc(slices.Clone(kinds), func(k match.Kind) bool { return k == match.Exec || k == match.AppImage })
		if len(kinds) == 0 {
			return Result{}, fmt.Errorf("bin lists several programs, but type %s has only one", forced)
		}
	}

	var files []match.File
	assets := map[string]forge.Asset{}
	for _, a := range rel.Assets {
		files = append(files, match.File{Name: a.Name, URL: a.URL})
		assets[a.URL] = a
	}
	f, kind, err := match.Choose(files, match.Query{
		Platform: info.Platform, Names: []string{t.Name, t.Bin, t.PkgName}, Kinds: kinds, Regex: t.Regex})
	if err != nil {
		return Result{}, err
	}
	j := &job{Installer: in, ctx: ctx, h: h, t: t, asset: assets[f.URL], kind: kind, version: rel.Tag}
	if j.asset.SHA256 == "" {
		j.note("the release gives no checksum for %s", f.Name)
	}
	if forced == "" && t.Regex == "" && !t.User && info.Native != "" && !kind.IsPackage() {
		j.note("the release has no %s for this host; using %s", info.Native, f.Name)
	}
	var text string
	if kind.IsPackage() {
		text, err = j.pkg(info)
	} else {
		text, err = j.binary(info)
	}
	switch {
	case err != nil:
		if j.preRan {
			j.note("pre_upgrade had already run; post_upgrade did not")
		}
	case j.upgrade && in.Test:
		for _, c := range t.PreUpgrade {
			j.note("would first run: %s", c)
		}
		for _, c := range t.PostUpgrade {
			j.note("would then run: %s", c)
		}
	case j.upgrade:
		if err = j.commands(info, t.PostUpgrade, t.PostUpgradeUser); err != nil {
			err = fmt.Errorf("%s, but post_upgrade failed%w", text, err)
		}
	}
	return Result{Text: text, Notes: j.notes}, err
}

func (j *job) note(format string, a ...any) { j.notes = append(j.notes, fmt.Sprintf(format, a...)) }

// fetch downloads the file unless an earlier host already needed it.
func (j *job) fetch() (string, error) {
	if p, ok := j.files[j.asset.URL]; ok {
		return p, nil
	}
	p, err := forge.Download(j.ctx, j.asset, j.Dir)
	if err != nil {
		return "", err
	}
	if j.files == nil {
		j.files = map[string]string{}
	}
	j.files[j.asset.URL] = p
	return p, nil
}

func upToDate(v string) string { return "up to date (" + v + ")" }

func leftAlone(v, tag string) string {
	return fmt.Sprintf("left alone: installed %s is newer than %s (--force to replace)", v, tag)
}

func (j *job) would(old string) string {
	j.upgrade = old != ""
	if old != "" {
		return fmt.Sprintf("would replace %s with %s", old, j.asset.Name)
	}
	return "would install " + j.asset.Name
}

func (j *job) did(old, now string) string {
	j.upgrade = old != ""
	if old != "" && old != now {
		return fmt.Sprintf("updated %s -> %s (%s)", old, now, j.kind)
	}
	if old != "" {
		return fmt.Sprintf("reinstalled %s (%s)", now, j.kind)
	}
	return fmt.Sprintf("installed %s (%s)", now, j.kind)
}

// Packages.

// installed returns the version the package manager has, or "".
func (j *job) installed(name string) (string, error) {
	n := host.Quote(name)
	var script string
	switch j.kind {
	case match.Deb:
		// The status separates installed packages from removed ones.
		script = `dpkg-query -W -f='${db:Status-Status} ${Version}\n' ` + n + ` 2>/dev/null | sed -n 's/^installed //p' | head -n 1`
	case match.RPM:
		script = `rpm -q --quiet ` + n + ` && rpm -q --qf '%{VERSION}-%{RELEASE}\n' ` + n + ` | tail -n 1; true`
	case match.Pacman:
		script = `pacman -Q ` + n + ` 2>/dev/null | cut -d' ' -f2`
	}
	out, err := j.h.Run(j.ctx, script)
	return strings.TrimSpace(out), err
}

// inspect reads the name and version from a package file on the host.
func (j *job) inspect(file string) (name, version string, err error) {
	q := host.Quote(file)
	script := map[match.Kind]string{
		match.Deb:    `dpkg-deb --showformat='${Package} ${Version}\n' --show ` + q,
		match.RPM:    `rpm -qp --qf '%{NAME} %{VERSION}-%{RELEASE}\n' ` + q,
		match.Pacman: `pacman -Qp ` + q,
	}[j.kind]
	out, err := j.h.Run(j.ctx, script)
	if err != nil {
		return "", "", fmt.Errorf("reading %s: %w", j.asset.Name, err)
	}
	f := strings.Fields(out)
	if len(f) != 2 {
		return "", "", fmt.Errorf("reading %s: unexpected answer %q", j.asset.Name, out)
	}
	return f[0], f[1], nil
}

func (j *job) pkg(info host.Info) (string, error) {
	name := j.t.PkgName
	if name == "" {
		name = strings.ToLower(j.t.Name)
	}
	old, err := j.installed(name)
	if err != nil {
		return "", err
	}
	if old != "" && !j.Force {
		order, ok := Compare(old, j.version)
		if ok && order == 0 {
			return upToDate(old), nil
		}
		// Only trust "newer" when the name is certain: an unrelated distro
		// package may share the repo's name.
		if ok && order > 0 && j.t.PkgName != "" {
			return leftAlone(old, j.version), nil
		}
	}
	if j.Test {
		return j.would(old), nil
	}

	local, err := j.fetch()
	if err != nil {
		return "", err
	}
	dir, remove, err := j.h.TempDir(j.ctx)
	if err != nil {
		return "", err
	}
	defer remove()
	file := path.Join(dir, "package"+packageExt(j.asset.Name))
	if err := j.h.Put(j.ctx, local, file); err != nil {
		return "", err
	}
	name, version, err := j.inspect(file)
	if err != nil {
		return "", err
	}
	if old, err = j.installed(name); err != nil {
		return "", err
	}
	order, ok := Compare(old, version)
	if old != "" && !j.Force && ok {
		if order == 0 {
			return upToDate(old), nil
		}
		if order > 0 {
			return leftAlone(old, version), nil
		}
	}

	q := host.Quote(file)
	var script string
	switch j.kind {
	case match.Deb:
		script = "DEBIAN_FRONTEND=noninteractive apt-get install -y " +
			"-o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold "
		if j.Force {
			script += "--reinstall --allow-downgrades "
		}
		script += q
	case match.RPM:
		verb := "install"
		if j.Force && old == version {
			verb = "reinstall"
		} else if j.Force && ok && order > 0 {
			verb = "downgrade"
		}
		// The host may have no internet: do not fail over unreachable repos.
		script = "dnf " + verb + " -y '--setopt=*.skip_if_unavailable=1' " + q
	case match.Pacman:
		script = "pacman -U --noconfirm " + q
	}
	if err := j.preUpgrade(info, old); err != nil {
		return "", err
	}
	if _, err := j.h.RunRoot(j.ctx, script+" </dev/null"); err != nil {
		return "", err
	}
	now, err := j.installed(name)
	if err != nil {
		return "", err
	}
	if now != version {
		return "", fmt.Errorf("the package manager reported success, but %s is at %q instead of %s", name, now, version)
	}
	for _, name := range j.bins() {
		stale := path.Join(DefaultDest, name)
		if _, err := j.h.Run(j.ctx, "[ -e "+host.Quote(stale)+" ]"); err == nil {
			j.note("%s also exists and may be run instead of the packaged one", stale)
		}
	}
	return j.did(old, now), nil
}

func packageExt(name string) string {
	for _, e := range []string{".deb", ".rpm", ".pkg.tar.zst", ".pkg.tar.xz"} {
		if strings.HasSuffix(strings.ToLower(name), e) {
			return e
		}
	}
	return ""
}

// commandLimit bounds one pre_upgrade or post_upgrade command.
const commandLimit = 2 * time.Minute

// preUpgrade runs the pre_upgrade commands if old is about to be replaced. All
// that can fail early, like the download, comes before it.
func (j *job) preUpgrade(info host.Info, old string) error {
	if old == "" || len(j.t.PreUpgrade) == 0 {
		return nil
	}
	if err := j.commands(info, j.t.PreUpgrade, j.t.PreUpgradeUser); err != nil {
		return fmt.Errorf("not upgraded, pre_upgrade failed%w", err)
	}
	j.preRan = true
	return nil
}

// commands runs cmds in order until one fails. The error continues a sentence.
func (j *job) commands(info host.Info, cmds []string, user string) error {
	for _, c := range cmds {
		if err := j.command(info, c, user); err != nil {
			if len(cmds) > 1 {
				return fmt.Errorf(" at %q: %w", c, err)
			}
			return fmt.Errorf(": %w", err)
		}
		j.note("ran: %s", c)
	}
	return nil
}

// command runs a configured command: as root, as the given user, or for a user
// install as the login user.
func (j *job) command(info host.Info, cmd, user string) error {
	if !j.kind.IsPackage() {
		// The directory may not be in the PATH of a non-login shell.
		cmd = "PATH=" + host.Quote(j.dest(info)) + ":$PATH; export PATH\n" + cmd
	}
	run := j.h.RunRoot
	if j.t.User {
		run = j.h.Run
	}
	line := "sh -c " + host.Quote(cmd)
	if u := user; u != "" && !j.t.User {
		// Per-user services find their sockets through XDG_RUNTIME_DIR, which
		// su does not always set.
		cmd = `d=/run/user/$(id -u); [ -z "$XDG_RUNTIME_DIR" ] && [ -d "$d" ] && export XDG_RUNTIME_DIR="$d"` + "\n" + cmd
		line = "su -s /bin/sh - " + host.Quote(u) + " -c " + host.Quote(cmd)
		if info.Platform.OS != "linux" {
			// Elsewhere su has no such -s, so the user's own shell starts sh.
			line = "su - " + host.Quote(u) + " -c " + host.Quote("sh -c "+host.Quote(cmd))
		}
	}
	ctx, cancel := context.WithTimeout(j.ctx, commandLimit)
	defer cancel()
	// The command may leave a daemon behind. Give it a file for its output: ssh
	// would wait for as long as the daemon held a pipe open.
	_, err := run(ctx, `out=$(mktemp) || exit 1
`+line+` >"$out" 2>&1 </dev/null
rc=$?
tail -n 20 "$out" >&2
rm -f "$out"
exit $rc`)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("no end after %s", commandLimit)
	}
	return err
}

// Binaries.

// bins returns all programs to install, the main one first.
func (j *job) bins() []string { return append([]string{j.t.Bin}, j.t.Extra...) }

func quoteAll(names []string) string {
	var q []string
	for _, n := range names {
		q = append(q, host.Quote(n))
	}
	return strings.Join(q, " ")
}

// dest is the directory for binaries.
func (j *job) dest(info host.Info) string {
	switch {
	case j.Dest != "":
		return j.Dest
	case j.t.User:
		return path.Join(info.Home, ".local/bin")
	case j.t.Dest != "":
		return j.t.Dest
	}
	return DefaultDest
}

func (j *job) binary(info host.Info) (string, error) {
	dest := j.dest(info)
	if !path.IsAbs(dest) {
		return "", fmt.Errorf("cannot tell the home directory (HOME is %q)", info.Home)
	}
	target := path.Join(dest, j.t.Bin)
	q := host.Quote(target)
	versionArgs := strings.Fields(j.t.VersionArgs)
	if len(versionArgs) == 0 {
		versionArgs = []string{"--version"}
	}
	out, err := j.h.Run(j.ctx, `d=`+host.Quote(dest)+`
set -- `+quoteAll(j.t.Extra)+`
for n; do
  if [ -d "$d/$n" ]; then printf 'rp:dir %s\n' "$n"
  elif [ ! -e "$d/$n" ]; then printf 'rp:missing %s\n' "$n"
  fi
done
f=`+q+`
if [ -d "$f" ]; then printf 'rp:dir %s\n' `+host.Quote(j.t.Bin)+`
elif [ -e "$f" ]; then echo rp:exists
  t=; command -v timeout >/dev/null 2>&1 && t="timeout 5"
  v=$($t "$f" `+quoteAll(versionArgs)+` </dev/null 2>&1) && printf '%s\n' "$v" | head -n 20
fi
exit 0`)
	if err != nil {
		return "", err
	}
	before, out, exists := strings.Cut(out, "rp:exists\n")
	var missing []string // of the extra programs
	for _, l := range strings.Split(before, "\n") {
		if n, ok := strings.CutPrefix(l, "rp:dir "); ok {
			return "", fmt.Errorf("%s is a directory", path.Join(dest, n))
		}
		if n, ok := strings.CutPrefix(l, "rp:missing "); ok {
			missing = append(missing, n)
		}
	}
	old := ""
	if exists {
		if old = inOutputRE.FindString(out); old == "" {
			old = "unknown version"
			j.note("%q shows no version, so this is installed on every run; version_args in the config can change that",
				j.t.Bin+" "+strings.Join(versionArgs, " "))
		}
	}
	add := "" // what is added to a main program that is up to date
	if order, ok := Compare(old, j.version); exists && ok && !j.Force {
		if order > 0 {
			if len(missing) > 0 {
				j.note("not installed: %s", strings.Join(missing, ", "))
			}
			return leftAlone(old, j.version), nil
		}
		if order == 0 {
			if len(missing) == 0 {
				return upToDate(old), nil
			}
			add = strings.Join(missing, ", ")
		}
	}
	if j.Test && add != "" {
		return fmt.Sprintf("would add %s from %s", add, j.asset.Name), nil
	}
	if j.Test {
		return j.would(old), nil
	}

	local, err := j.fetch()
	if err != nil {
		return "", err
	}
	names := j.bins()
	locals := []string{local}
	archive := ""
	if j.kind == match.Tar || j.kind == match.Zip {
		archive, locals = local, nil
		var want []wanted
		for i, name := range names {
			w := wanted{pattern: regexp.QuoteMeta(name), hint: "correct bin in the config"}
			if i == 0 {
				w.hint = "set srcbin in the config"
				if j.t.SrcBin != "" {
					w.pattern = match.Expand(j.t.SrcBin, info.Platform)
				}
			}
			j.n++
			w.out = filepath.Join(j.Dir, fmt.Sprintf("bin-%d", j.n))
			want, locals = append(want, w), append(locals, w.out)
		}
		others, err := extract(archive, j.kind, want)
		if err != nil {
			return "", err
		}
		if len(others) > 0 && !j.told[j.asset.URL] {
			if j.told == nil {
				j.told = map[string]bool{}
			}
			j.told[j.asset.URL] = true
			j.note("the archive has more programs, which bin in the config can list: %s", strings.Join(others, ", "))
		}
	}
	if j.kind == match.Exec && match.Compressed.MatchString(j.asset.Name) {
		j.n++
		locals[0] = filepath.Join(j.Dir, fmt.Sprintf("bin-%d", j.n))
		if err := unpack(local, locals[0]); err != nil {
			return "", err
		}
	}
	dir, remove, err := j.h.TempDir(j.ctx)
	if err != nil {
		return "", err
	}
	defer remove()
	for i, name := range names {
		if err := j.h.Put(j.ctx, locals[i], path.Join(dir, name)); err != nil {
			return "", err
		}
	}
	var run runner = j.h.RunRoot
	if j.h.IsLocal() {
		// Do not use sudo for a directory the user can write to.
		if _, err := j.h.Run(j.ctx, "[ -w "+host.Quote(dest)+" ]"); err == nil || j.t.User {
			run = j.h.Run
		}
	}
	if add == "" {
		if err := j.preUpgrade(info, old); err != nil {
			return "", err
		}
	}
	// Copy next to the targets, then rename: safe while a program runs. The main
	// one goes last, as its version tells the next run whether all is done.
	order := append(slices.Clone(j.t.Extra), j.t.Bin)
	if _, err := run(j.ctx, fmt.Sprintf(`set -e
src=%s
d=%s
set -- %s
mkdir -p "$d"
trap 'for n; do rm -f "$d/$n.new.$$"; done' EXIT
for n; do
  cp "$src/$n" "$d/$n.new.$$"
  chmod 755 "$d/$n.new.$$"
done
for n; do mv -f "$d/$n.new.$$" "$d/$n"; done`, host.Quote(dir), host.Quote(dest), quoteAll(order))); err != nil {
		return "", fmt.Errorf("installing %s in %s: %w", strings.Join(names, ", "), dest, err)
	}
	now := normal(j.version)
	if now == "" {
		now = j.version
	}
	var text string
	if add != "" {
		text = fmt.Sprintf("added %s (%s) in %s", add, j.kind, dest)
	} else {
		text = j.did(old, now) + " in " + dest
		if len(names) > 1 {
			text += ": " + strings.Join(names, ", ")
		}
	}
	if archive != "" {
		text += j.man(archive, dest, info, run)
	}
	return text, nil
}
