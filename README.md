# repo-package

Install programs from the releases page of a git repo, on this machine or on many
others over ssh. Each host gets the file that suits it:

    repo-package --host host1,host2 --host host3 github.com/twpayne/chezmoi

| Host | Gets |
|---|---|
| Debian, Ubuntu and relatives | the deb, installed with `apt-get` |
| Fedora, RHEL and relatives | the rpm, installed with `dnf` |
| Arch and relatives | the pacman package, installed with `pacman` |
| anything else, or no such package in the release | a binary from a tarball, zip, plain executable (also compressed, like `tool_linux_amd64.bz2`) or AppImage, in `/usr/local/bin` |

Hosts that already have the latest version are skipped without downloading anything.
Files are downloaded once to this machine and copied over ssh, so the hosts need no
internet access. (If a package needs other packages, the host must be able to get those
from its own repositories.) Downloads are checked against the checksum the site publishes;
if it has none, you get a note. If one host fails, the others still go ahead, and the exit
status is 1.

## Requirements

- Your ssh key must let you in as `root@HOST`, or as yourself with `--user`. Nothing
  extra is installed on the hosts.
- On the machine you run it on, it uses no ssh, but `sudo` (or `doas`) when needed. That is
  the default without `--host`, and also for `--host localhost` and the machine's own name.
  `--host root@NAME` does use ssh, even to itself.
- Hosts can run Linux, macOS, FreeBSD or OpenBSD on amd64 or arm64. Packages are for
  Linux only; the others get a binary.

## Build

    make
    sudo make install      # into /usr/local/bin; or: make install PREFIX=~/.local

`make check` runs the tests. Building needs Go 1.23 or newer, and GNU make (`gmake` on
the BSDs).

## Releases

Pushing a tag like `v1.0.0` runs `.forgejo/workflows/build-release.yml`. It tests, builds
for Linux (amd64, arm64), macOS (amd64, arm64), FreeBSD (amd64) and OpenBSD (amd64), and
publishes the release. The tag must match the version in `version.go`. `make dist` builds
the same files in `dist/release/`.

The same files then go to every mirror that is set up with `MIRROR_*` variables and
secrets, along with the code; see the action `custom-mirror-push`. `mirror.yml` pushes the
code after every push to `main`. Mirrors build nothing themselves.

Running the workflow again for a tag that is already published from the same commit
builds nothing: it uses the published files and only updates the mirrors. Tick `rebuild`
under "Run workflow" to build anyway.

repo-package can then update itself:

    repo-package src.erdely.in/mike/repo-package

## Options

`man repo-package` explains them too, and `repo-package --help` lists them.

| Option | Meaning |
|---|---|
| `--host HOST[,HOST...]` | install on these hosts, as root over ssh; can be given more than once (default: `default_hosts` in the config, or else this machine) |
| `--test` | show what would happen, change nothing |
| `--force` | install even when up to date; also replaces a newer version |
| `--dest DIR` | directory for binaries, instead of `/usr/local/bin` or what the config says |
| `--user` | no root: log in as your usual ssh user (or `USER@HOST`) and put a binary in that user's `~/.local/bin` |
| `--no-user` | install as root even if the config says `user = true` |
| `--arch ARCH` | use `amd64` or `arm64` instead of detecting it |
| `--stdlib LIB` | use `gnu` or `musl` instead of detecting it |
| `-c`, `--config FILE` | read this config file instead of `~/.config/repo-package/config.toml` |
| `-v`, `--verbose` | show the output of the commands that are run |
| `--version` | print the version |
| `-h`, `--help` | print a short help text |

These use one type of file only:

| Option | Type |
|---|---|
| `-d`, `--deb` | deb package |
| `-r`, `--rpm` | rpm package |
| `-p`, `--pacman` | pacman package |
| `-t`, `--tar` | tarball |
| `-z`, `--zip` | zip file |
| `-x`, `--executable` | plain executable, also compressed, like `tool_linux_amd64.bz2` |
| `-a`, `--appimage` | AppImage |

Set `GITHUB_TOKEN` if you reach GitHub's limit of 60 requests an hour. Each package
takes one request per run, however many hosts there are.

## Configuration

Most repos need none. When a repo names its files unusually, add an entry to
`~/.config/repo-package/config.toml`. [config.example.toml](config.example.toml) has
entries to copy, and `man 5 repo-package` explains the settings too. If several files fit
equally well, repo-package lists them and stops rather than guess; a `regex` in the config
settles it.

### Settings for a package

They go in a table `[package.NAME]`, where `NAME` is what you type. All are optional.

| Setting | Meaning | Default |
|---|---|---|
| `repo` | the repo, like `"owner/repo"` or `"codeberg.org/owner/repo"` | `NAME/NAME` on GitHub |
| `release_search` | use the newest release whose whole tag matches this regular expression; drafts and prereleases are skipped | the latest release |
| `type` | always use this type of file (see below) | the host's own package, or else the first of the other types that the release has |
| `regex` | regular expression for the release file to use, matched against any part of its URL | chosen by file name |
| `bin` | file name of the installed program, or a list of several from one tarball or zip | the repo name |
| `srcbin` | regular expression for the whole name of the program inside a tarball or zip; with several, of the first one | same as `bin` |
| `pkgname` | name the package manager uses | the repo name in lower case |
| `version_args` | arguments that make the program print its version | `"--version"` |
| `default_hosts` | host, or a list, to install on when there is no `--host` | this machine |
| `dest` | directory for binaries | `"/usr/local/bin"` |
| `user` | `true`: always install like `--user`, ignoring `dest` | `false` |
| `pre_upgrade` | shell command, or a list, to run on the host right before an upgrade | none |
| `pre_upgrade_user` | user that runs `pre_upgrade` | root |
| `post_upgrade` | shell command, or a list, to run on the host right after an upgrade | none |
| `post_upgrade_user` | user that runs `post_upgrade` | root |
| `host` | tables `[package.NAME.host.HOST]` with other settings on one host (see below) | none |

The types are `deb`, `rpm`, `pacman`, `tar`, `zip`, `executable` and `appimage`. There is no
type for a single compressed program like `tool_linux_amd64.bz2`: it is an `executable`.

`regex` and `srcbin` can contain `{ARCH}`, `{SYSTEM}` and `{STDLIB}`, which match the usual
names for the host's architecture (amd64, x86_64), system (linux; darwin, macos) and C
library (gnu, glibc; musl). A `regex` for a tarball or zip is used even on hosts that could
use a package.

    [package.alloy]
    repo = 'grafana/alloy'
    regex = '/alloy-{SYSTEM}-{ARCH}\.zip$'
    srcbin = 'alloy-{SYSTEM}-{ARCH}'
    dest = '/usr/local/sbin'

### Settings for a host

They go in a table `[host.HOST]` and override what is detected there, for all packages.
`--arch` and `--stdlib` override them in turn.

| Setting | Meaning |
|---|---|
| `arch` | `"amd64"` or `"arm64"` |
| `stdlib` | `"gnu"` or `"musl"` |

### Several programs

To install several programs from one tarball or zip, list them:

    [package.age]
    repo = "FiloSottile/age"
    bin = ["age", "age-keygen", "age-inspect"]

The first is the main program: its version decides whether the host is up to date. If one
of the others is missing on a host, they are installed again. A name that is not in the
archive stops the install before anything changes. Compiled programs in the archive that
are not listed are mentioned in a note. Hosts that get a deb, rpm or pacman package ignore
the list.

### User installs

To always install a program like `--user` does, set that in its entry:

    [package.age]
    repo = "FiloSottile/age"
    user = true

`--no-user` overrides it for one run. One run can mix both kinds of install; each host
then gets two ssh logins, one as root and one as you. Changing the setting does not remove
a copy that is already installed in the other place.

### Default hosts

To always install a program on the same hosts, list them:

    [package.atuin]
    repo = "atuinsh/atuin"
    default_hosts = ["mercury", "tarvos"]

`repo-package atuin` then goes to both, and `--host` overrides the list: `--host localhost`
installs on this machine only. The list can name the machine you run it on, so the same
config works on all of them. With several packages in one run, each goes to its own hosts.

### Commands around an upgrade

To run commands on the host around an upgrade, for example to restart a service:

    [package.atuin]
    repo = "atuinsh/atuin"
    pre_upgrade = "systemctl stop something"
    post_upgrade = ["atuin daemon restart", "atuin --version"]
    post_upgrade_user = "yourname"

Each is one command or a list. A list runs in order, each command in a shell of its own,
and stops at the first one that fails. They run as root unless `pre_upgrade_user` or
`post_upgrade_user` is set (in a user install, always as the user you log in as). Each has
2 minutes. They do not run
for a first install or when the host is already up to date.

- `pre_upgrade` runs at the last moment, when the new files are already on the host. If it
  fails, the host is not upgraded.
- If the upgrade itself fails after that, `post_upgrade` does not run, and a note says so:
  a service that `pre_upgrade` stopped is then still stopped.
- If `post_upgrade` fails, the host counts as failed even though the upgrade is done; fix
  the cause and use `--force` to run it all again.

### Different settings on one host

A host can have its own settings for a package. What you leave out stays as it is for the
package, and `""` turns a command off:

    [package.atuin.host.tarvos]
    post_upgrade = ["command1", "command2"]

Everything but `repo`, `release_search` and `default_hosts` can be set this way. The name is the one given to
`--host`; quote it if it has dots, as in `[package.atuin.host."tarvos.example.com"]`. When
you run repo-package on tarvos itself, its own host name works too.

### Versions

A binary's version comes from running it with `--version`. Programs that do not support
that are installed again on every run, with a note. If a program has another way to show its
version, set it:

    [package.restic]
    repo = "restic/restic"
    version_args = "version"

## Good to know

Files compressed with xz or zstd need the `xz` or `zstd` program on the machine where you
run repo-package. Others need nothing.

Man pages in a tarball or zip are installed along with the binary, in `share/man` next to
its `bin` directory: `/usr/local/share/man`, or `~/.local/share/man` with `--user`. `man`
finds them there when the `bin` directory is in your `PATH`. OpenBSD differs: there they go
to `/usr/local/man`, and `--user` needs `MANPATH`. A directory from `--dest` or `dest` that
is not called `bin` or `sbin` gets no man pages. For a program that is already up to date,
use `--force` once to add its man pages.

## Supported sites

- GitHub: `owner/repo` or `github.com/owner/repo`
- Codeberg: `codeberg.org/owner/repo`
- Any Gitea or Forgejo site over https: `git.example.com/owner/repo`, with `:PORT` if needed

Public repos only. Planned: GitLab.

## The old script

`repo-package.sh` is the earlier Bash version, kept until this one has proven itself. It
needs a `parseopts.sh` that is not in this repo. `software.conf` is its configuration;
`config.example.toml` is the same settings converted.
