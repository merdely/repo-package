# repo-package in Go: design

Items marked **[call]** are my choices, not something you asked for. Change any of them.

## Why

Some tools (chezmoi on Debian, for example) aren't in the distro's repositories but
publish packages or binaries on their git repo's releases page. One command should
install or update such a tool on many machines running different distros:

    repo-package --host host1,host2 --host host5,host6 github.com/owner/repo

## Goals

- Each host gets the right file for its own distro and architecture.
- Nothing is downloaded for hosts that are already current.
- One bad host does not stop the rest, and failures are obvious.
- A single binary on your machine; nothing installed on the hosts.

**Non-goals:** a database of what is installed where, uninstalling, dependency handling
beyond what apt/dnf/pacman do, managing remote sudo passwords.

**Would make it a failure:** installing the wrong file, or reporting success when an
install failed.

## Approaches considered

| Approach | Trade-off |
|---|---|
| Repair the Bash script | No build step, keeps the config format. Mixed hosts, versions and more forges grow the parts that are already fragile. |
| **Go, using the system `ssh`** (picked) | One binary, testable logic, your keys and `~/.ssh/config` keep working. Needs a build and a one-time config conversion. |
| Go with a built-in SSH library | No `ssh` binary needed, but it would reimplement ssh config, agent and known-hosts handling. |

You chose Go. Using the system `ssh` is **[call]**.

## Command line

    repo-package [options] REPO...

| Option | Meaning |
|---|---|
| `--host A,B` | Target hosts; repeatable, comma-separated. Default: this machine |
| `REPO` | `github.com/owner/repo`, `owner/repo` (GitHub), or a config alias; one or more, required |
| `--force` | Download and reinstall even if current; may downgrade |
| `--test` | Connect and look, print what would happen, change nothing |
| `-d -r -p -t -z -x -a` | Force deb, rpm, pacman, tar, zip, executable, appimage |
| `--arch`, `--stdlib` | Override detection for all hosts in the run |
| `--dest DIR` | Directory for binaries (default `/usr/local/bin`) |
| `--user` | No root: log in as the usual ssh user (or `USER@HOST`), binary into that user's `~/.local/bin` |
| `-c`, `-v`, `-h` | Config file, verbose, help |

`--upgrade` and `--system` go away: both are now the default behaviour. **[call]**
No package given is an error.

## Hosts

- Connects as `root@HOST`, using your key. `user@HOST` is accepted, but that user must
  have uid 0 or the host is reported as failed. With `--user`, `root@` is not added and
  no root is needed.
- Host names, FQDNs and IP addresses are passed to ssh unchanged.
- Password login is disabled and there is a 10 second connect timeout, so a host without
  your key fails instead of waiting. Host-key and key-passphrase prompts still work.
- One shared connection per host (ssh ControlMaster), closed at the end.
- Hosts are handled one at a time, so output and prompts stay readable. **[call]**
- This machine is used when no `--host` is given, or for `--host localhost`. It uses
  `sudo` on your terminal when not already root.

One probe per host reads `/etc/os-release` (`ID`, `ID_LIKE`), `uname -s`, `uname -m`, uid
and glibc/musl.

| Distro family | Package type | Installed with |
|---|---|---|
| debian (Debian, Ubuntu, ...) | deb | `apt-get install -y` (noninteractive) |
| fedora / rhel | rpm | `dnf install -y` |
| arch | pacman | `pacman -U --noconfirm` |
| anything else | none | binary only |

## Choosing the file

1. A `regex` in the config wins for the types it names; otherwise match automatically.
2. Automatic matching requires the host's architecture by any of its usual names
   (amd64/x86_64/x64, arm64/aarch64), compared as whole words. The OS name is **not**
   required for deb, rpm and pacman files: chezmoi's and vector's rpms omit "linux".
   It is required for everything else.
3. Checksum, signature and SBOM files are never candidates.
4. If several remain: prefer the package whose name equals the repo name (netbird, not
   netbird-ui, even when netbird itself lacks this architecture), then the host's glibc/musl, then a file naming neither.
5. Still several: fail for that host, list them, and suggest a config `regex`. Never guess.
6. No native package: fall back through tar, zip, executable, AppImage. The output says
   when this happened. A forced type does not fall back.

For archives, the binary is the file whose base name matches `srcbin` (default: `bin`,
default: repo name) exactly. If several match, the only executable one is used (shell
completions often share the name). Otherwise zero or several matches is an error.

## Deciding whether to install

Package names can differ from repo names (`cli/cli` ships `gh`), so:

1. Ask the host for the installed version: `dpkg-query`, `rpm -q` or `pacman -Q` using
   the config's `pkgname` (default: repo name). For binaries, run `DEST/BIN --version`
   with a 5 second limit and take the first version-looking number.
2. Same as the release tag, ignoring a leading `v` and a package revision such as `-1`:
   report "up to date" and download nothing.
3. Otherwise download. For packages, read the real name and version from the file on the
   host and check again, so a misnamed package costs a download, not a reinstall.
4. Installed version newer than the release: leave it and say so. **[call]**
5. Version unknown: install.

`--force` skips all of this and uses each package manager's reinstall mode.

## Downloading and installing

- Each distinct file is downloaded once per run to a private temp directory.
- HTTP errors fail. The file is checked against the SHA-256 digest in GitHub's release
  data (present on every asset of all 8 repos I checked). A mismatch fails; a missing
  digest is a warning.
- Files go to a private temp directory on the host over the ssh connection, removed
  afterwards even on failure.
- Binaries are installed mode 755 under a temporary name, then renamed into place, so a
  running program is replaced safely.
- `GITHUB_TOKEN`, if set, is sent only to the GitHub API.

Output is one line per host and package, then a total. Exit codes: 0 all good, 1 any
host failed, 2 bad usage or config.

## Config

TOML at `~/.config/repo-package/config.toml`, so it is data and never executed. **[call]**

    [package.neovim]
    repo = "neovim/neovim"
    bin  = "nvim"

    [package.vector]
    repo           = "vectordotdev/vector"
    release_search = "v[0-9].*"
    dest           = "/usr/local/sbin"

    [host.host7]
    arch   = "arm64"
    stdlib = "musl"

Package keys: `repo`, `regex`, `srcbin`, `bin`, `pkgname`, `type`, `dest`,
`release_search`. `{ARCH}`, `{SYSTEM}` and `{STDLIB}` still work. An entry applies whether
you type the alias or `owner/repo`; if several aliases share a repo (vmagent, vmauth), use
the alias. Unknown keys are errors, to catch typos. `sudo` is dropped: installs run as root.

I will convert the repo's `software.conf` to an example. Entries with a tar or zip `regex`
(alloy, netbird, vector) keep using the archive unless you remove it.

`post_upgrade` is a shell command run on the host after an installed version was replaced
(also by `--force`), never after a first install. It runs as root, as `post_upgrade_user`
through `su`, or with `--user` as the login user. Output goes to a file, so a daemon it
starts cannot hold the ssh session open; it may take 2 minutes. A failure fails the host.

## Forges

GitHub, and Gitea/Forgejo/Codeberg through the same client, since they share GitHub's
release format. Any unknown site is taken to be Gitea or Forgejo, so self-hosted ones need
no configuration. `GITHUB_TOKEN` is never sent to them. GitLab comes later and gives a
clear "not supported yet" error until then.

## Code and tests

    main.go             flags, exit codes
    internal/config     TOML
    internal/forge      GitHub releases, download, digest
    internal/match      choose the file (pure logic)
    internal/host       ssh/local execution, probe
    internal/install    version check, installing by type

One dependency (a TOML parser). Tests:
- `match`: table tests using real file lists from chezmoi, netbird, vector, cli and others.
- `forge`: a local test HTTP server.
- `host` and `install`: a fake `ssh`, including regressions for each Bash bug found.
- Not testable in my sandbox: real installs. You would try one Debian, one Arch and one
  Fedora host with `--test`, then for real, before the Bash script is removed.

The Bash script is renamed `repo-package.sh` and stays until then; the Go binary builds to
`repo-package` in the top directory (ignored by git).
