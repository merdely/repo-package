// Package host runs commands on this machine or on another one over ssh.
package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"repo-package/internal/match"
)

// Local is the host name that means this machine.
const Local = "localhost"

// IsSelf reports whether name means this machine: localhost or its own host name,
// in full or up to the first dot. A name with a user, like root@NAME, asks for ssh.
func IsSelf(name string) bool {
	for _, n := range append(SelfNames(), Local) {
		if strings.EqualFold(name, n) {
			return true
		}
	}
	return false
}

// SelfNames returns the host name of this machine, in full and up to the first dot.
func SelfNames() []string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return nil
	}
	short, _, _ := strings.Cut(h, ".")
	if short == "" {
		return []string{h}
	}
	return []string{h, short}
}

// Host is a machine to install on.
type Host struct {
	Name    string    // as the user gave it
	Verbose io.Writer // when set, receives commands' own output

	target  string // what ssh connects to; empty for this machine
	root    bool   // whether root rights are needed there
	control string // ssh control socket
}

// Info is what Probe learned about a host.
type Info struct {
	Distro   string
	Native   match.Kind // empty when no known package manager was found
	Platform match.Platform
	Home     string // home directory of the login user
}

// Open connects to name: as root, or with asUser as whatever user ssh picks.
// dir must be a short private directory for sockets.
func Open(ctx context.Context, name, dir string, asUser bool) (*Host, error) {
	h := &Host{Name: name, root: !asUser}
	if IsSelf(name) {
		return h, nil
	}
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, " \t\n") {
		return nil, fmt.Errorf("bad host name %q", name)
	}
	h.target = name
	if h.root && !strings.Contains(name, "@") {
		h.target = "root@" + name
	}
	sock, err := os.MkdirTemp(dir, "s")
	if err != nil {
		return nil, err
	}
	h.control = filepath.Join(sock, "c")

	// Start one shared connection. It stays in the background holding its
	// stderr open, so stderr must be a file: a pipe would never reach EOF.
	errFile, err := os.Create(filepath.Join(sock, "err"))
	if err != nil {
		return nil, err
	}
	defer errFile.Close()
	cmd := exec.CommandContext(ctx, "ssh", "-M", "-N", "-f",
		"-S", h.control,
		"-o", "ControlPersist=yes",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15",
		"-o", "PasswordAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
		"--", h.target)
	cmd.Stderr = errFile
	if err := cmd.Run(); err != nil {
		msg, _ := os.ReadFile(errFile.Name())
		return nil, commandError(err, string(msg))
	}
	return h, nil
}

// Close ends the shared connection.
func (h *Host) Close() {
	if h.target == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "ssh", "-S", h.control, "-O", "exit", "--", h.target).Run()
}

// IsLocal reports whether this is the machine we run on.
func (h *Host) IsLocal() bool { return h.target == "" }

// Quote makes s one literal word for a POSIX shell.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Run executes a POSIX shell script and returns its standard output.
func (h *Host) Run(ctx context.Context, script string) (string, error) {
	return h.run(ctx, script, false, nil)
}

// RunRoot is Run with root rights: directly over ssh, through sudo here.
func (h *Host) RunRoot(ctx context.Context, script string) (string, error) {
	return h.run(ctx, script, true, nil)
}

func (h *Host) run(ctx context.Context, script string, root bool, stdin io.Reader) (string, error) {
	var cmd *exec.Cmd
	switch {
	case h.target != "":
		// The remote login shell may be anything, so hand the script to sh.
		cmd = exec.CommandContext(ctx, "ssh", "-S", h.control, "-o", "ControlMaster=no",
			"-o", "PasswordAuthentication=no", "-o", "KbdInteractiveAuthentication=no",
			"-o", "ConnectTimeout=10", "-T", "--", h.target, "sh -c "+Quote(script))
	case root && os.Geteuid() != 0:
		cmd = exec.CommandContext(ctx, rootTool(), "sh", "-c", script)
	default:
		cmd = exec.CommandContext(ctx, "sh", "-c", script)
	}
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &out, &errOut
	if h.Verbose != nil {
		cmd.Stdout = io.MultiWriter(&out, h.Verbose)
		cmd.Stderr = io.MultiWriter(&errOut, h.Verbose)
	}
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return out.String(), commandError(err, errOut.String())
	}
	return out.String(), nil
}

// rootTool is the program that gives root rights here: OpenBSD has doas.
func rootTool() string {
	if _, err := exec.LookPath("sudo"); err != nil {
		if _, err := exec.LookPath("doas"); err == nil {
			return "doas"
		}
	}
	return "sudo"
}

// commandError prefers what the command said over its exit code.
func commandError(err error, stderr string) error {
	var keep []string
	for _, l := range strings.Split(stderr, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			keep = append(keep, l)
		}
	}
	if len(keep) == 0 {
		return err
	}
	if len(keep) > 4 {
		keep = keep[len(keep)-4:]
	}
	return errors.New(strings.Join(keep, "; "))
}

// TempDir makes a private directory on the host and returns it with its remover.
func (h *Host) TempDir(ctx context.Context) (string, func(), error) {
	out, err := h.Run(ctx, "mktemp -d /tmp/repo-package.XXXXXXXXXX")
	if err != nil {
		return "", nil, fmt.Errorf("temporary directory: %w", err)
	}
	dir := strings.TrimSpace(out)
	if i := strings.LastIndex(dir, "\n"); i >= 0 {
		dir = dir[i+1:] // skip anything a login script printed
	}
	if !strings.HasPrefix(dir, "/tmp/repo-package.") {
		return "", nil, fmt.Errorf("temporary directory: unexpected answer %q", dir)
	}
	return dir, func() {
		// Clean up even after an interrupt.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = h.Run(ctx, "rm -rf "+Quote(dir))
	}, nil
}

// Put copies a file from this machine to path on the host.
func (h *Host) Put(ctx context.Context, from, path string) error {
	f, err := os.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := h.run(ctx, "cat > "+Quote(path), false, f); err != nil {
		return fmt.Errorf("copying file: %w", err)
	}
	return nil
}

const probeScript = `
[ -r /etc/os-release ] && . /etc/os-release
echo "rp:id=$ID"
echo "rp:like=$ID_LIKE"
echo "rp:os=$(uname -s)"
echo "rp:arch=$(uname -m)"
echo "rp:uid=$(id -u)"
echo "rp:home=$HOME"
echo "rp:dpkg=$(dpkg --print-architecture 2>/dev/null)"
for m in apt-get dnf pacman; do command -v $m >/dev/null 2>&1 && echo "rp:has=$m"; done
if ldd --version 2>&1 | grep -qi musl || ls /lib/ld-musl-* >/dev/null 2>&1 && ! ldd --version 2>&1 | grep -qiE 'glibc|gnu'
then echo rp:libc=musl; else echo rp:libc=gnu; fi
`

// Overrides replace detected values; empty fields keep the detection.
type Overrides struct {
	Arch, Libc string
}

// Probe finds out what the host is.
func (h *Host) Probe(ctx context.Context, o Overrides) (Info, error) {
	out, err := h.Run(ctx, probeScript)
	if err != nil {
		return Info{}, err
	}
	v, has := map[string]string{}, map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		k, val, ok := strings.Cut(strings.TrimPrefix(l, "rp:"), "=")
		if !ok || !strings.HasPrefix(l, "rp:") {
			continue
		}
		if k == "has" {
			has[val] = true
		} else {
			v[k] = val
		}
	}
	in := Info{Distro: v["id"], Home: v["home"]}
	in.Platform.OS = strings.ToLower(v["os"])
	if in.Distro == "" {
		in.Distro = in.Platform.OS
	}
	if !h.IsLocal() && h.root && v["uid"] != "0" {
		return in, fmt.Errorf("%s is not root (uid %s); use --user for an install without root", h.target, v["uid"])
	}
	for _, id := range strings.Fields(v["id"] + " " + v["like"]) {
		switch {
		case (id == "debian" || id == "ubuntu") && has["apt-get"]:
			in.Native = match.Deb
		case (id == "fedora" || id == "rhel" || id == "centos") && has["dnf"]:
			in.Native = match.RPM
		case id == "arch" && has["pacman"]:
			in.Native = match.Pacman
		}
		if in.Native != "" {
			break
		}
	}
	arch := v["arch"]
	if in.Native == match.Deb && v["dpkg"] != "" {
		arch = v["dpkg"] // a 64-bit kernel may run a 32-bit system
	}
	if o.Arch != "" {
		arch = o.Arch
	}
	if in.Platform.Arch, err = match.ParseArch(arch); err != nil {
		return in, err
	}
	libc := v["libc"]
	if o.Libc != "" {
		libc = o.Libc
	}
	in.Platform.Libc, err = match.ParseLibc(libc)
	return in, err
}
