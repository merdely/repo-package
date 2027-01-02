// Package match picks the right release file for a machine. It is pure logic.
package match

import (
	"fmt"
	"regexp"
	"strings"
)

// Kind is a type of release file.
type Kind string

const (
	Deb      Kind = "deb"
	RPM      Kind = "rpm"
	Pacman   Kind = "pacman"
	Tar      Kind = "tar"
	Zip      Kind = "zip"
	Exec     Kind = "executable"
	AppImage Kind = "appimage"
)

// BinaryKinds are the kinds that hold a plain binary, in order of preference.
var BinaryKinds = []Kind{Tar, Zip, Exec, AppImage}

// IsPackage reports whether a package manager installs this kind.
func (k Kind) IsPackage() bool { return k == Deb || k == RPM || k == Pacman }

// ParseKind converts a configured type name. It accepts the older spellings.
func ParseKind(s string) (Kind, error) {
	switch strings.ToLower(s) {
	case "deb":
		return Deb, nil
	case "rpm":
		return RPM, nil
	case "pacman":
		return Pacman, nil
	case "tar", "tarball":
		return Tar, nil
	case "zip", "zipfile":
		return Zip, nil
	case "exec", "executable":
		return Exec, nil
	case "appimage":
		return AppImage, nil
	}
	return "", fmt.Errorf("unknown type %q (use deb, rpm, pacman, tar, zip, executable or appimage)", s)
}

// Platform describes the target machine. Arch and Libc hold canonical names.
type Platform struct {
	OS   string // "linux", "darwin", "freebsd" or "openbsd"
	Arch string // "amd64" or "arm64"
	Libc string // "gnu" or "musl"
}

var archNames = map[string]string{
	"amd64": "amd64|x86_64|x64",
	"arm64": "arm64|aarch64",
}

// osNames lists the words release files use for each system.
var osNames = map[string][]string{
	"linux":   {"linux"},
	"darwin":  {"darwin", "macos"},
	"freebsd": {"freebsd"},
	"openbsd": {"openbsd"},
	"netbsd":  {"netbsd"},
	"windows": {"windows"},
	"solaris": {"solaris", "illumos"},
	"android": {"android"},
}

// namesOS reports whether a lower-case file name mentions the system.
func namesOS(file, os string) bool {
	for _, w := range osNames[os] {
		if strings.Contains(file, w) {
			return true
		}
	}
	return false
}

// namesOtherOS reports whether a lower-case file name mentions another system.
func namesOtherOS(file, os string) bool {
	for other := range osNames {
		if other != os && namesOS(file, other) {
			return true
		}
	}
	return false
}

// ParseArch converts any usual architecture name to its canonical one.
func ParseArch(s string) (string, error) {
	switch strings.ToLower(s) {
	case "amd64", "x86_64", "x64":
		return "amd64", nil
	case "arm64", "aarch64":
		return "arm64", nil
	}
	return "", fmt.Errorf("architecture %q is not supported (use amd64 or arm64)", s)
}

// ParseLibc converts any usual C library name to its canonical one.
func ParseLibc(s string) (string, error) {
	switch strings.ToLower(s) {
	case "gnu", "glibc", "libc":
		return "gnu", nil
	case "musl":
		return "musl", nil
	}
	return "", fmt.Errorf("standard library %q is not supported (use gnu or musl)", s)
}

// Expand replaces {ARCH}, {SYSTEM} and {STDLIB} in a configured pattern.
func Expand(pattern string, p Platform) string {
	libc := "(musl)"
	if p.Libc != "musl" {
		libc = "(glibc|gnu)"
	}
	system := regexp.QuoteMeta(p.OS)
	if w := osNames[p.OS]; len(w) > 1 {
		system = "(" + strings.Join(w, "|") + ")"
	}
	return strings.NewReplacer(
		"{ARCH}", "("+archNames[p.Arch]+")",
		"{SYSTEM}", system,
		"{STDLIB}", libc,
	).Replace(pattern)
}

// File is one downloadable release file.
type File struct {
	Name, URL string
}

// Query says what to look for.
type Query struct {
	Platform Platform
	Names    []string // names the project may use: repo, binary, package
	Kinds    []Kind   // acceptable kinds, best first
	Regex    string   // configured pattern matched against the URL, optional
}

// AmbiguousError means several files fit equally well.
type AmbiguousError struct {
	Kind  Kind
	Files []string
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%d %s files fit equally well; set a regex in the config to pick one of: %s",
		len(e.Files), e.Kind, strings.Join(e.Files, ", "))
}

func wordRE(alternatives string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^a-z0-9])(` + alternatives + `)([^a-z0-9]|$)`)
}

// Compressed matches the extension of a single compressed file.
var Compressed = regexp.MustCompile(`(?i)\.(gz|bz2|xz|zst)$`)

var (
	anyArch = wordRE(`amd64|x86_64|x64|arm64|aarch64`)
	muslRE  = wordRE(`musl`)
	gnuRE   = wordRE(`gnu|glibc`)
	notFile = regexp.MustCompile(`checksum|sha(1|256|512)|md5|sbom`)
	leadRE  = regexp.MustCompile(`^(.+?)[-_.](v?[0-9]|linux|darwin|macos|windows|freebsd|openbsd|netbsd|amd64|x86_64|x64|x86|i[3-6]86|386|arm|aarch64|musl|gnu)`)
)

// kindOf classifies a file by name; ok is false for anything not installable.
func kindOf(name string) (Kind, bool) {
	n := strings.ToLower(name)
	has := func(suffixes ...string) bool {
		for _, s := range suffixes {
			if strings.HasSuffix(n, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has(".deb"):
		return Deb, true
	case has(".rpm"):
		return RPM, true
	case has(".pkg.tar.zst", ".pkg.tar.xz"):
		return Pacman, true
	case has(".tar", ".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".tar.xz", ".txz", ".tar.zst"):
		return Tar, true
	case has(".zip"):
		return Zip, true
	case has(".appimage"):
		return AppImage, true
	}
	// A bare executable, perhaps compressed, has no other extension: its last dotted part names the
	// architecture (tool-linux-amd64, tool_v1.2.0_linux_amd64).
	n = Compressed.ReplaceAllString(n, "")
	last := n[strings.LastIndex(n, ".")+1:]
	if anyArch.MatchString(last) && !notFile.MatchString(n) {
		return Exec, true
	}
	return "", false
}

// lead returns the project part of a file name: netbird-ui_0.86.1_linux -> netbird-ui.
func lead(name string) string {
	if m := leadRE.FindStringSubmatch(strings.ToLower(name)); m != nil {
		return m[1]
	}
	return ""
}

// prefer keeps the files that satisfy ok, or all of them when none do.
func prefer(files []File, ok func(string) bool) []File {
	if kept := filter(files, ok); len(kept) > 0 {
		return kept
	}
	return files
}

func filter(files []File, ok func(string) bool) []File {
	var kept []File
	for _, f := range files {
		if ok(strings.ToLower(f.Name)) {
			kept = append(kept, f)
		}
	}
	return kept
}

// Choose returns the best file for the query, or an error; it never guesses.
func Choose(files []File, q Query) (File, Kind, error) {
	byKind := map[Kind][]File{}
	if q.Regex != "" {
		re, err := regexp.Compile("(?i)" + Expand(q.Regex, q.Platform))
		if err != nil {
			return File{}, "", fmt.Errorf("bad regex: %w", err)
		}
		found := false
		for _, f := range files {
			if !re.MatchString(f.URL) {
				continue
			}
			k, ok := kindOf(f.Name)
			if !ok && len(q.Kinds) == 1 && q.Kinds[0] == Exec {
				k, ok = Exec, true // the user named this exact file
			}
			if ok {
				found = true
				byKind[k] = append(byKind[k], f)
			}
		}
		if !found {
			return File{}, "", fmt.Errorf("the configured regex matches no installable file in this release")
		}
		for _, k := range q.Kinds {
			if len(byKind[k]) > 0 {
				return narrow(byKind[k], k, q)
			}
		}
		byKind = map[Kind][]File{} // the regex is about other kinds
	}

	for _, f := range files {
		if k, ok := kindOf(f.Name); ok {
			byKind[k] = append(byKind[k], f)
		}
	}
	arch := wordRE(archNames[q.Platform.Arch])
	for _, k := range q.Kinds {
		// Narrow by project name before architecture, so that a sibling
		// package is never used because the real one lacks this architecture.
		c := prefer(byKind[k], func(n string) bool { return matchesName(n, q.Names) })
		c = filter(c, func(n string) bool {
			if !arch.MatchString(n) || namesOtherOS(n, q.Platform.OS) {
				return false
			}
			if k.IsPackage() {
				return true
			}
			// A glibc binary does not run on a musl machine.
			return namesOS(n, q.Platform.OS) &&
				!(q.Platform.Libc == "musl" && gnuRE.MatchString(n))
		})
		if len(c) > 0 {
			return narrow(c, k, q)
		}
	}
	var kinds []string
	for _, k := range q.Kinds {
		kinds = append(kinds, string(k))
	}
	return File{}, "", fmt.Errorf("no %s file for %s %s in this release",
		strings.Join(kinds, "/"), q.Platform.OS, q.Platform.Arch)
}

func matchesName(file string, names []string) bool {
	l := lead(file)
	for _, n := range names {
		if n != "" && strings.EqualFold(l, n) {
			return true
		}
	}
	return false
}

func narrow(c []File, k Kind, q Query) (File, Kind, error) {
	own, other := gnuRE, muslRE
	if q.Platform.Libc == "musl" {
		own, other = muslRE, gnuRE
	}
	c = prefer(c, func(n string) bool { return matchesName(n, q.Names) })
	c = prefer(c, own.MatchString)
	c = prefer(c, func(n string) bool { return !other.MatchString(n) })
	// The same file in several compressions: take the most portable one.
	exts := []string{".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".tar.xz", ".txz"}
	if k == Exec {
		if plain := filter(c, func(n string) bool { return !Compressed.MatchString(n) }); len(plain) == 1 && sameStem(c) {
			c = plain
		}
		exts = []string{".gz", ".bz2", ".xz"}
	}
	for _, ext := range exts {
		if one := filter(c, func(n string) bool { return strings.HasSuffix(n, ext) }); len(one) == 1 && sameStem(c) {
			c = one
			break
		}
	}
	if len(c) == 1 {
		return c[0], k, nil
	}
	var names []string
	for _, f := range c {
		names = append(names, f.Name)
	}
	return File{}, "", &AmbiguousError{Kind: k, Files: names}
}

var tarExt = regexp.MustCompile(`(?i)\.(tar(\.[a-z0-9]+)?|tgz|tbz2|txz)$`)

func stem(name string) string {
	return Compressed.ReplaceAllString(tarExt.ReplaceAllString(name, ""), "")
}

func sameStem(files []File) bool {
	for _, f := range files {
		if stem(f.Name) != stem(files[0].Name) {
			return false
		}
	}
	return true
}
