// Package release maps PyPI mistralai-agents versions to Go module tags and extracts release notes.
package release

import (
	"bufio"
	"fmt"
	"regexp"
	"strings"
)

var pep440 = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:(a|b|rc)(\d+))?$`)

var goTag = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)(?:-(alpha|beta|rc)\.(\d+))?$`)

var preToGo = map[string]string{"a": "alpha", "b": "beta", "rc": "rc"}

// GoTag converts a PyPI version (1.2.0rc3) to a Go module tag (v1.2.0-rc.3).
func GoTag(pypi string) (string, error) {
	m := pep440.FindStringSubmatch(pypi)
	if m == nil {
		return "", fmt.Errorf("unsupported PyPI version %q", pypi)
	}
	tag := fmt.Sprintf("v%s.%s.%s", m[1], m[2], m[3])
	if m[4] != "" {
		tag += fmt.Sprintf("-%s.%s", preToGo[m[4]], m[5])
	}
	return tag, nil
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
