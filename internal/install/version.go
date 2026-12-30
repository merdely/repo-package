package install

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	epochRE    = regexp.MustCompile(`^[0-9]+:`)
	numberRE   = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*`)
	revisionRE = regexp.MustCompile(`-[0-9][A-Za-z0-9.+~]*$`)
	inOutputRE = regexp.MustCompile(`[0-9]+\.[0-9]+(\.[0-9]+)*(-(rc|alpha|beta|pre|dev)[A-Za-z0-9.]*)?`)
)

// normal strips an epoch and any word before the number: v1.2, 2:1.2, jq-1.2.
func normal(v string) string {
	v = epochRE.ReplaceAllString(strings.TrimSpace(v), "")
	if i := strings.IndexAny(v, "0123456789"); i > 0 {
		v = v[i:]
	}
	return v
}

// Compare orders an installed version against a wanted one, ignoring the
// installed package's revision. ok is false when they cannot be compared.
func Compare(installed, wanted string) (order int, ok bool) {
	a, b := normal(installed), normal(wanted)
	if a != "" && a == b {
		return 0, true
	}
	a = revisionRE.ReplaceAllString(a, "")
	na, nb := numberRE.FindString(a), numberRE.FindString(b)
	if na == "" || nb == "" {
		return 0, false
	}
	pa, pb := strings.Split(na, "."), strings.Split(nb, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		x, y := part(pa, i), part(pb, i)
		if x != y {
			if x < y {
				return -1, true
			}
			return 1, true
		}
	}
	clean := strings.NewReplacer("~", "", "-", "", "_", "", ".", "")
	if clean.Replace(a[len(na):]) == clean.Replace(b[len(nb):]) {
		return 0, true
	}
	return 0, false // same number, different suffix (rc1 against final)
}

func part(p []string, i int) uint64 {
	if i >= len(p) {
		return 0
	}
	n, _ := strconv.ParseUint(p[i], 10, 64)
	return n
}
