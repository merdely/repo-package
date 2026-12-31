package host

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"repo-package/internal/match"
)

func write(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRealSSH talks to a real sshd through a pipe, so it needs no network.
func TestRealSSH(t *testing.T) {
	ssh, err1 := exec.LookPath("ssh")
	sshd, err2 := exec.LookPath("sshd")
	if err1 != nil || err2 != nil {
		t.Skip("needs ssh and sshd")
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	d, err := os.MkdirTemp("/tmp", "rpt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	for _, k := range []string{"hostkey", "key", "otherkey"} {
		if o, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(d, k)).CombinedOutput(); err != nil {
			t.Fatalf("%s", o)
		}
	}
	_ = os.Mkdir(filepath.Join(d, "bin"), 0o755)
	write(t, d+"/sshd_config", "HostKey "+d+"/hostkey\nAuthorizedKeysFile "+d+"/key.pub\nStrictModes no\nPidFile none\n"+
		"SetEnv PATH="+d+"/bin:/usr/bin:/bin\n")
	if o, err := exec.Command(sshd, "-t", "-f", d+"/sshd_config").CombinedOutput(); err != nil {
		t.Skipf("sshd cannot run here: %s", o)
	}
	client := func(key string) {
		cfg := write(t, d+"/ssh_config", "Host *\nIdentityFile "+d+"/"+key+"\nIdentitiesOnly yes\nIdentityAgent none\n"+
			"StrictHostKeyChecking no\nUserKnownHostsFile /dev/null\nLogLevel ERROR\nProxyCommand "+sshd+" -i -f "+d+"/sshd_config\n")
		_ = os.Chmod(cfg, 0o600)
	}
	client("key")
	write(t, d+"/bin/ssh", "#!/bin/sh\nexec "+ssh+" -F "+d+"/ssh_config \"$@\"\n")
	t.Setenv("PATH", d+"/bin:"+os.Getenv("PATH"))

	ctx := context.Background()
	h, err := Open(ctx, me.Username+"@testhost", d, false)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := h.Run(ctx, `printf '%s' "it's \$HOME \"q\""`); err != nil || out != `it's $HOME "q"` {
		t.Errorf("quoting: %q %v", out, err)
	}
	if _, err := h.Run(ctx, "echo broken >&2; exit 3"); err == nil || err.Error() != "broken" {
		t.Errorf("remote error: %v", err)
	}
	dir, remove, err := h.TempDir(ctx)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("\x00\xff\r\nbinary", 200000)
	if err := h.Put(ctx, write(t, d+"/src", body), dir+"/dst"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dir + "/dst"); string(got) != body {
		t.Error("copied file differs")
	}
	remove()
	if _, err := os.Stat(dir); err == nil {
		t.Error("remote temporary directory left behind")
	}
	if me.Uid != "0" {
		if _, err := h.Probe(ctx, Overrides{Arch: "amd64"}); err == nil || !strings.Contains(err.Error(), "not root") {
			t.Errorf("non-root login: %v", err)
		}
	}
	write(t, d+"/bin/id", "#!/bin/sh\necho 0\n")
	if in, err := h.Probe(ctx, Overrides{Arch: "arm64", Libc: "musl"}); err != nil || in.Platform != (match.Platform{OS: "linux", Arch: "arm64", Libc: "musl"}) {
		t.Errorf("probe: %+v %v", in, err)
	}
	h.Close()
	// ssh confirms the exit first and removes its socket a moment later.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(h.control); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Error("shared connection still open")
			break
		}
	}
	// As a user: no root needed, and ssh picks the login name.
	_ = os.Remove(d + "/bin/id")
	u, err := Open(ctx, "testhost", d, true)
	if err != nil {
		t.Fatal(err)
	}
	if in, err := u.Probe(ctx, Overrides{Arch: "amd64"}); err != nil || in.Home != me.HomeDir {
		t.Errorf("user login: %+v %v", in, err)
	}
	u.Close()
	client("otherkey")
	if _, err := Open(ctx, "testhost", d, true); err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("wrong key: %v", err)
	}
}

func TestRootTool(t *testing.T) {
	d := t.TempDir()
	t.Setenv("PATH", d)
	write(t, d+"/doas", "")
	if got := rootTool(); got != "doas" {
		t.Errorf("only doas: %s", got)
	}
	write(t, d+"/sudo", "")
	if got := rootTool(); got != "sudo" {
		t.Errorf("both: %s", got)
	}
}

func TestOpenRejectsBadNames(t *testing.T) {
	for _, n := range []string{"", "-oProxyCommand=x", "a b"} {
		if _, err := Open(context.Background(), n, t.TempDir(), false); err == nil {
			t.Errorf("accepted %q", n)
		}
	}
}
