# repo-package Go Implementation Plan

> **For agentic workers:** implement inline with superpowers:executing-plans.

**Goal:** One command installs or updates a tool from its GitHub releases on many mixed-distro hosts.

**Architecture:** `main.go` parses flags and loops hosts x packages. Pure logic (`config`, `match`, versions) is separate from side effects (`forge` HTTP, `host` ssh/sh, `install`).

**Tech Stack:** Go standard library, `github.com/BurntSushi/toml`, system `ssh`.

**Spec:** `docs/superpowers/specs/2026-12-30-repo-package-go-design.md`

## Global Constraints

- Only dependency: the TOML parser. Nothing is installed on hosts.
- Connect as `root@HOST`; uid 0 required; 10 second connect timeout; password login off.
- Exit codes: 0 good, 1 any failure, 2 usage or config error.
- Never guess between files; never report success without checking.
- `GITHUB_TOKEN` goes to the API only.

## Review Focus

1. Only `netbird-ui` exists for this arch: must fail, not install it (Task 2).
2. An unrelated distro package shares the repo's name and is newer: must not be reported as current (Task 5).
3. Archive also holds a completion file named like the binary: pick the executable one (Task 5).
4. 32-bit userland on a 64-bit kernel: use dpkg's architecture (Task 4).
5. An older copy in `/usr/local/bin` hides the newly installed package: print a note (Task 5).

## Tasks

### Task 1: config
- [x] `Load(path string, required bool) (*Config, error)`: unknown keys, bad types and bad regexes are errors.
- [x] `(*Config) Resolve(arg string) (Target, error)`: alias, `owner/repo`, `github.com/owner/repo`, URL; shared repo without an alias is an error.
- [x] Convert `software.conf` to `config.example.toml`; a test loads it.

### Task 2: match
- [x] `Choose([]File, Query) (File, Kind, error)`: tables from real release lists (`testdata/*.txt`).

### Task 3: forge
- [x] `(*GitHub) Release(ctx, owner, repo, search)` and `Download(ctx, asset, dir)`: tested with httptest for 404, rate limit, digest mismatch, missing digest, token not leaked.

### Task 4: host
- [x] `Open`, `Run`, `RunRoot`, `Put`, `Probe`, `Close`: tested with a fake `ssh`; names passed unchanged.

### Task 5: install
- [x] `Compare(installed, wanted string) (int, bool)`, `ExtractBinary`, `(*Installer) Install(...) Result`.

### Task 6: command
- [x] `run(args, stdout, stderr) int`: end-to-end tests with fake ssh and package managers, one failing host, exact exit codes.
- [x] README, saved patch in /output.
