// Package install brings one package on one host up to date.
package install

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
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
	User  bool       // binary in the login user's ~/.local/bin, without root
	Force bool
	Test  bool

	files map[string]string // URL to local path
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
	case forced.IsPackage() && in.User:
		return Result{}, fmt.Errorf("%s packages need root and cannot be a user install", forced)
	case forced.IsPackage() && forced != info.Native:
		return Result{}, fmt.Errorf("%s cannot install %s packages", info.Distro, forced)
	case forced != "":
		kinds = []match.Kind{forced}
	case info.Native != "" && !in.User:
		kinds = append([]match.Kind{info.Native}, match.BinaryKinds...)
	default:
		kinds = match.BinaryKinds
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
	if forced == "" && t.Regex == "" && !in.User && info.Native != "" && !kind.IsPackage() {
		j.note("the release has no %s for this host; using %s", info.Native, f.Name)
	}
	var text string
	if kind.IsPackage() {
		text, err = j.pkg()
	} else {
		text, err = j.binary(info)
	}
	if err == nil && j.upgrade && t.PostUpgrade != "" {
		if in.Test {
			j.note("would then run: %s", t.PostUpgrade)
		} else if err = j.postUpgrade(info); err != nil {
			err = fmt.Errorf("%s, but post_upgrade failed: %w", text, err)
		} else {
			j.note("ran: %s", t.PostUpgrade)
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

func (j *job) pkg() (string, error) {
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
	stale := path.Join(DefaultDest, j.t.Bin)
	if _, err := j.h.Run(j.ctx, "[ -e "+host.Quote(stale)+" ]"); err == nil {
		j.note("%s also exists and may be run instead of the packaged one", stale)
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

// postUpgradeLimit bounds a post_upgrade command.
const postUpgradeLimit = 2 * time.Minute

// postUpgrade runs the configured command: as root, as post_upgrade_user, or
// with --user as the login user.
func (j *job) postUpgrade(info host.Info) error {
	cmd := j.t.PostUpgrade
	if !j.kind.IsPackage() {
		// The directory may not be in the PATH of a non-login shell.
		cmd = "PATH=" + host.Quote(j.dest(info)) + ":$PATH; export PATH\n" + cmd
	}
	run := j.h.RunRoot
	if j.User {
		run = j.h.Run
	}
	line := "sh -c " + host.Quote(cmd)
	if u := j.t.PostUpgradeUser; u != "" && !j.User {
		// Per-user services find their sockets through XDG_RUNTIME_DIR, which
		// su does not always set.
		cmd = `d=/run/user/$(id -u); [ -z "$XDG_RUNTIME_DIR" ] && [ -d "$d" ] && export XDG_RUNTIME_DIR="$d"` + "\n" + cmd
		line = "su -s /bin/sh - " + host.Quote(u) + " -c " + host.Quote(cmd)
		if info.Platform.OS != "linux" {
			// Elsewhere su has no such -s, so the user's own shell starts sh.
			line = "su - " + host.Quote(u) + " -c " + host.Quote("sh -c "+host.Quote(cmd))
		}
	}
	ctx, cancel := context.WithTimeout(j.ctx, postUpgradeLimit)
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
		return fmt.Errorf("no end after %s", postUpgradeLimit)
	}
	return err
}

// Binaries.

// dest is the directory for binaries.
func (j *job) dest(info host.Info) string {
	switch {
	case j.Dest != "":
		return j.Dest
	case j.User:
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
	out, err := j.h.Run(j.ctx, `f=`+q+`
if [ -d "$f" ]; then echo rp:dir
elif [ -e "$f" ]; then echo rp:exists
  t=; command -v timeout >/dev/null 2>&1 && t="timeout 5"
  v=$($t "$f" --version </dev/null 2>&1) && printf '%s\n' "$v" | head -n 20
fi
exit 0`)
	if err != nil {
		return "", err
	}
	before, out, exists := strings.Cut(out, "rp:exists\n")
	if !exists && strings.Contains(before, "rp:dir") {
		return "", fmt.Errorf("%s is a directory", target)
	}
	old := ""
	if exists {
		if old = inOutputRE.FindString(out); old == "" {
			old = "unknown version"
		}
	}
	if order, ok := Compare(old, j.version); exists && ok && !j.Force {
		if order == 0 {
			return upToDate(old), nil
		}
		if order > 0 {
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
	archive := ""
	if j.kind == match.Tar || j.kind == match.Zip {
		archive = local
		pattern := regexp.QuoteMeta(j.t.Bin)
		if j.t.SrcBin != "" {
			pattern = match.Expand(j.t.SrcBin, info.Platform)
		}
		j.n++
		bin := filepath.Join(j.Dir, fmt.Sprintf("bin-%d", j.n))
		if err := ExtractBinary(local, j.kind, pattern, bin); err != nil {
			return "", err
		}
		local = bin
	}
	dir, remove, err := j.h.TempDir(j.ctx)
	if err != nil {
		return "", err
	}
	defer remove()
	tmp := path.Join(dir, "binary")
	if err := j.h.Put(j.ctx, local, tmp); err != nil {
		return "", err
	}
	var run runner = j.h.RunRoot
	if j.h.IsLocal() {
		// Do not use sudo for a directory the user can write to.
		if _, err := j.h.Run(j.ctx, "[ -w "+host.Quote(dest)+" ]"); err == nil || j.User {
			run = j.h.Run
		}
	}
	// Copy next to the target, then rename: safe while the program runs.
	if _, err := run(j.ctx, fmt.Sprintf(`set -e
mkdir -p %s
new=%s.new.$$
trap 'rm -f "$new"' EXIT
cp %s "$new"
chmod 755 "$new"
mv -f "$new" %s`, host.Quote(dest), q, host.Quote(tmp), q)); err != nil {
		return "", fmt.Errorf("installing %s: %w", target, err)
	}
	now := normal(j.version)
	if now == "" {
		now = j.version
	}
	text := j.did(old, now) + " in " + dest
	if archive != "" {
		text += j.man(archive, dest, info, run)
	}
	return text, nil
}
