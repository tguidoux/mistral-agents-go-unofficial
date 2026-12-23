// Package release maps PyPI mistralai-agents versions to Go module tags and extracts release notes.
package release

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var pep440 = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:(a|b|rc)(\d+))?$`)

// postOrDev matches PEP 440 post-releases (1.2.1.post1) and development releases (1.2.1.dev1, 1.2.1rc1.dev2).
var postOrDev = regexp.MustCompile(`[.-]?(post|dev)\d*$`)

// ErrUnmappable is returned for PyPI versions that have no Go tag: post-releases (.postN) and development
// releases (.devN). Semantic versioning has no slot after a final release, and a dev release is not meant to
// be mirrored, so such a release needs a manual decision (usually a patch bump of the port).
var ErrUnmappable = errors.New("PyPI post and dev releases have no Go module tag")

var goTag = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)(?:-(alpha|beta|rc)\.(\d+))?$`)

var preToGo = map[string]string{"a": "alpha", "b": "beta", "rc": "rc"}

// GoTag converts a PyPI version (1.2.0rc3) to a Go module tag (v1.2.0-rc.3).
func GoTag(pypi string) (string, error) {
	m := pep440.FindStringSubmatch(pypi)
	if m == nil {
		if postOrDev.MatchString(pypi) {
			return "", fmt.Errorf("%w: %q", ErrUnmappable, pypi)
		}
		return "", fmt.Errorf("unsupported PyPI version %q", pypi)
	}
	tag := fmt.Sprintf("v%s.%s.%s", m[1], m[2], m[3])
	if m[4] != "" {
		tag += fmt.Sprintf("-%s.%s", preToGo[m[4]], m[5])
	}
	return tag, nil
}

// Version is a PyPI version of the subset GoTag maps: X.Y.Z with an optional aN, bN or rcN pre-release.
type Version struct {
	Major, Minor, Patch int
	// Pre is "a", "b", "rc" or "" for a final release.
	Pre  string
	PreN int
}

// ParseVersion parses a PyPI version GoTag can map.
func ParseVersion(pypi string) (Version, error) {
	if _, err := GoTag(pypi); err != nil {
		return Version{}, err
	}
	m := pep440.FindStringSubmatch(pypi)
	n := func(s string) int { i, _ := strconv.Atoi(s); return i }
	return Version{Major: n(m[1]), Minor: n(m[2]), Patch: n(m[3]), Pre: m[4], PreN: n(m[5])}, nil
}

// preRank orders pre-release phases as PEP 440 does: aN < bN < rcN < final.
var preRank = map[string]int{"a": 0, "b": 1, "rc": 2, "": 3}

// Compare orders two versions by PEP 440 precedence: -1 if v < o, 0 if equal, +1 if v > o.
func (v Version) Compare(o Version) int {
	return cmp.Or(
		cmp.Compare(v.Major, o.Major),
		cmp.Compare(v.Minor, o.Minor),
		cmp.Compare(v.Patch, o.Patch),
		cmp.Compare(preRank[v.Pre], preRank[o.Pre]),
		cmp.Compare(v.PreN, o.PreN),
	)
}

// Newest returns the highest of versions by PEP 440 order, pre-releases included. Versions GoTag cannot map
// (.postN, .devN, local versions, ...) are skipped. It returns "" when none is mappable.
func Newest(versions []string) string {
	var best string
	var bestV Version
	for _, s := range versions {
		v, err := ParseVersion(s)
		if err != nil {
			continue
		}
		if best == "" || v.Compare(bestV) > 0 {
			best, bestV = s, v
		}
	}
	return best
}

// IsNewer reports whether candidate is strictly newer than current by PEP 440 order.
func IsNewer(candidate, current string) (bool, error) {
	c, err := ParseVersion(candidate)
	if err != nil {
		return false, err
	}
	cur, err := ParseVersion(current)
	if err != nil {
		return false, err
	}
	return c.Compare(cur) > 0, nil
}

// PyPIVersion converts a Go module tag (v1.2.0-rc.3) back to its PyPI version (1.2.0rc3).
func PyPIVersion(tag string) (string, error) {
	m := goTag.FindStringSubmatch(tag)
	if m == nil {
		return "", fmt.Errorf("unsupported Go tag %q", tag)
	}
	v := fmt.Sprintf("%s.%s.%s", m[1], m[2], m[3])
	for py, g := range preToGo {
		if m[4] == g {
			v += py + m[5]
		}
	}
	return v, nil
}

// Notes returns the CHANGELOG.md section of the given PyPI version, without its heading.
func Notes(changelog, version string) (string, error) {
	var out []string
	in := false
	sc := bufio.NewScanner(strings.NewReader(changelog))
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "## ") {
			if in {
				break
			}
			in = strings.HasPrefix(line, "## ["+version+"]")
			continue
		}
		if in {
			out = append(out, line)
		}
	}
	if !in && len(out) == 0 {
		return "", fmt.Errorf("CHANGELOG.md has no section for %s", version)
	}
	return strings.TrimSpace(strings.Join(out, "\n")) + "\n", nil
}

// Git runs a git command and returns its standard output.
type Git func(args ...string) (string, error)

// CheckTagIsNew fails when tag already exists locally or on origin. Go module versions are immutable: a tag
// that moves after it was fetched breaks go.sum for everyone who fetched it, so a released tag is never
// re-created; publish a new version instead.
func CheckTagIsNew(tag string, git Git) error {
	if out, err := git("tag", "--list", tag); err != nil {
		return fmt.Errorf("list local tags: %w", err)
	} else if strings.TrimSpace(out) != "" {
		return fmt.Errorf("tag %s already exists locally; released tags are never moved, bump the version instead", tag)
	}
	out, err := git("ls-remote", "--tags", "origin", "refs/tags/"+tag)
	if err != nil {
		return fmt.Errorf("list tags on origin: %w", err)
	}
	if strings.TrimSpace(out) != "" {
		return fmt.Errorf("tag %s already exists on origin; released tags are never moved, bump the version instead", tag)
	}
	return nil
}
