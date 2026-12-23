// Package skills installs the skills the SDK ships into a project, for the user's coding agent (Python
// _cli_commands/skills/install.py).
package skills

import (
	"bytes"
	"embed"
	"os"
	"path/filepath"
	"sort"
)

//go:embed bundled
var bundled embed.FS

// Skills maps the name `agents skills add` takes to the folder under bundled/ it installs. The folder is the
// skill's name, which coding agents accept only as letters, digits and hyphens: no dot.
var Skills = map[string]string{"migrate-1.1": "migrate-1-1"}

// SkillsDir is the project skills folder that coding agents read.
const SkillsDir = ".agents/skills"

// Outcome is what installing a skill changed.
type Outcome string

// The outcomes.
const (
	Added     Outcome = "added"
	Updated   Outcome = "updated"
	Unchanged Outcome = "unchanged"
)

// Install copies the shipped skill name into ./.agents/skills/<skill>/. It returns that folder and what changed.
// The shipped files replace the installed ones, so a run after an SDK upgrade brings the skill up to date. A
// file the user added beside them stays.
func Install(name string) (string, Outcome, error) {
	folder := Skills[name]
	target := filepath.Join(SkillsDir, folder)
	entryFile := filepath.Join(target, "SKILL.md")
	_, statErr := os.Stat(entryFile)
	existed := statErr == nil
	changed := false
	root := "bundled/" + folder
	var walk func(dir string, relative string) error
	walk = func(dir, relative string) error {
		entries, err := bundled.ReadDir(dir)
		if err != nil {
			return err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			rel := filepath.Join(relative, entry.Name())
			if entry.IsDir() {
				if err := walk(filepath.Join(dir, entry.Name()), rel); err != nil {
					return err
				}
				continue
			}
			content, err := bundled.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				return err
			}
			path := filepath.Join(target, rel)
			if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, content) {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, content, 0o644); err != nil {
				return err
			}
			changed = true
		}
		return nil
	}
	if err := walk(root, "."); err != nil {
		return "", "", err
	}
	if !existed {
		return target, Added, nil
	}
	if changed {
		return target, Updated, nil
	}
	return target, Unchanged, nil
}

// Names lists the skills the SDK ships, in name order.
func Names() []string {
	names := make([]string, 0, len(Skills))
	for name := range Skills {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
