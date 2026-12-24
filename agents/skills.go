package agents

import (
	"encoding/base64"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Skills mirror vibe_agents.sdk.authoring.skills and contracts (LocalSkillBundle, LocalSkillFile).

// AgentSkill is an entry of Agent skills: *LocalSkillBundle, *RegistrySkill, *SandboxWorkspaceSkills or
// *AllRegistrySkills.
type AgentSkill interface{ agentSkill() }

// SkillEntryFile is the file that makes a directory a skill.
const SkillEntryFile = "SKILL.md"

// LocalSkillFile is one file of a local skill.
type LocalSkillFile struct {
	Path          string `json:"path"`
	ContentBase64 string `json:"content_base64"`
	Executable    bool   `json:"executable"`
}

// Validate checks the file as Python's model does.
func (f LocalSkillFile) Validate() error {
	if f.Path == "" {
		return NewSdkError("LocalSkillFile path: String should have at least 1 character")
	}
	if _, err := base64.StdEncoding.Strict().DecodeString(f.ContentBase64); err != nil {
		return NewSdkError("content_base64 must be valid base64")
	}
	return nil
}

// LocalSkillBundle is a skill whose files the agent carries.
type LocalSkillBundle struct {
	Files []LocalSkillFile `json:"files"`
	// Directory is the absolute directory it was read from, or "".
	Directory string `json:"-"`
}

// LocalSkillBundleFromDirectory reads the skill in dir, which must hold a SKILL.md. Every file must be a regular
// file.
func LocalSkillBundleFromDirectory(dir string) (*LocalSkillBundle, error) {
	info, err := os.Stat(filepath.Join(dir, SkillEntryFile))
	if err != nil || !info.Mode().IsRegular() {
		return nil, sdkErrorf("%s is not a skill directory: it has no %s.", dir, SkillEntryFile)
	}
	var files []LocalSkillFile
	err = filepath.WalkDir(dir, func(entry string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		info, err := os.Lstat(entry)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return sdkErrorf("skill files must be regular files: %s", entry)
		}
		content, err := os.ReadFile(entry)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, entry)
		if err != nil {
			return err
		}
		files = append(files, LocalSkillFile{
			Path:          filepath.ToSlash(relative),
			ContentBase64: base64.StdEncoding.EncodeToString(content),
			Executable:    info.Mode().Perm()&0o111 != 0,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b LocalSkillFile) int { return strings.Compare(a.Path, b.Path) })
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	return &LocalSkillBundle{Files: files, Directory: absolute}, nil
}

// RegistrySkill is one skill of the workspace's AI Registry.
type RegistrySkill struct {
	ID string `json:"id"`
	// Version is the exact version, or nil for the latest.
	Version *int `json:"version,omitempty"`
}

var uuidPattern = regexp.MustCompile(`^(?i)(urn:uuid:)?\{?[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}\}?$`)

// Validate checks the skill as Python's model does.
func (r RegistrySkill) Validate() error {
	if !uuidPattern.MatchString(r.ID) {
		return NewSdkError("RegistrySkill id: Input should be a valid UUID")
	}
	if r.Version != nil && *r.Version < 1 {
		return NewSdkError("RegistrySkill version: Input should be greater than or equal to 1")
	}
	return nil
}

// SandboxWorkspaceSkills serves the skills already in the sandbox: a folder with a SKILL.md under one of Dirs, in
// Root or in a repository directly below it.
type SandboxWorkspaceSkills struct {
	// Root is an absolute sandbox path, or "" for the sandbox workspace.
	Root string `json:"root,omitempty"`
	// Dirs defaults to .agents/skills and .vibe/skills.
	Dirs []string `json:"dirs"`
}

// DefaultSkillDirs are the directories SandboxWorkspaceSkills looks in by default.
var DefaultSkillDirs = []string{".agents/skills", ".vibe/skills"}

// NewSandboxWorkspaceSkills returns the declaration with normalized paths.
func NewSandboxWorkspaceSkills(root string, dirs ...string) (*SandboxWorkspaceSkills, error) {
	skills := &SandboxWorkspaceSkills{Root: root, Dirs: dirs}
	return skills, skills.normalize()
}

func (s *SandboxWorkspaceSkills) normalize() error {
	if s.Root != "" {
		root, err := normalizedSandboxRoot(s.Root)
		if err != nil {
			return err
		}
		s.Root = root
	}
	if s.Dirs == nil {
		s.Dirs = slices.Clone(DefaultSkillDirs)
	}
	if len(s.Dirs) == 0 {
		return NewSdkError("SandboxWorkspaceSkills dirs: Tuple should have at least 1 item after validation, not 0")
	}
	for i, dir := range s.Dirs {
		normalized, err := normalizedRelativePath(dir)
		if err != nil {
			return err
		}
		s.Dirs[i] = normalized
	}
	return nil
}

func normalizedRelativePath(p string) (string, error) {
	if p == "" || strings.ContainsAny(p, "\x00\\") || strings.HasPrefix(p, "/") {
		return "", sdkErrorf("file path must be relative to the root: %s", pyfmt.Repr(p))
	}
	if slices.Contains(strings.Split(p, "/"), "..") {
		return "", sdkErrorf("file path must stay under the root: %s", pyfmt.Repr(p))
	}
	normalized := path.Clean(p)
	if normalized == "" || normalized == "." {
		return "", sdkErrorf("file path must name a file: %s", pyfmt.Repr(p))
	}
	return normalized, nil
}

func normalizedSandboxRoot(root string) (string, error) {
	if strings.Contains(root, "\x00") || !strings.HasPrefix(root, "/") || slices.Contains(strings.Split(root, "/"), "..") {
		return "", sdkErrorf("sandbox root must be an absolute path without '..': %s", pyfmt.Repr(root))
	}
	normalized := "/" + strings.TrimLeft(path.Clean(root), "/")
	if normalized == "/" {
		return "", NewSdkError("sandbox root must not be '/'")
	}
	return normalized, nil
}

// AllRegistrySkills gives the agent every skill of the workspace's AI Registry (Python agents.all_registry_skills()).
type AllRegistrySkills struct{}

// NewAllRegistrySkills is agents.all_registry_skills().
func NewAllRegistrySkills() *AllRegistrySkills { return &AllRegistrySkills{} }

func (*LocalSkillBundle) agentSkill()       {}
func (*RegistrySkill) agentSkill()          {}
func (*SandboxWorkspaceSkills) agentSkill() {}
func (*AllRegistrySkills) agentSkill()      {}

// splitSkills separates the skills the agent carries from the sandbox's and the registry selection.
func splitSkills(entries []AgentSkill) ([]AgentSkill, []*SandboxWorkspaceSkills, *AllRegistrySkills, error) {
	var written []AgentSkill
	var found []*SandboxWorkspaceSkills
	var discovery *AllRegistrySkills
	for _, entry := range entries {
		switch e := entry.(type) {
		case *AllRegistrySkills:
			if discovery != nil {
				return nil, nil, nil, NewSdkError("Harness skills accept at most one all_registry_skills() selection")
			}
			discovery = e
		case *SandboxWorkspaceSkills:
			if e == nil {
				return nil, nil, nil, notASkill()
			}
			copied := *e
			copied.Dirs = slices.Clone(e.Dirs)
			if err := copied.normalize(); err != nil {
				return nil, nil, nil, err
			}
			found = append(found, &copied)
		case *LocalSkillBundle:
			if e == nil {
				return nil, nil, nil, notASkill()
			}
			for _, file := range e.Files {
				if err := file.Validate(); err != nil {
					return nil, nil, nil, err
				}
			}
			written = append(written, e)
		case *RegistrySkill:
			if e == nil {
				return nil, nil, nil, notASkill()
			}
			if err := e.Validate(); err != nil {
				return nil, nil, nil, err
			}
			written = append(written, e)
		default:
			return nil, nil, nil, notASkill()
		}
	}
	return written, found, discovery, nil
}

func notASkill() error {
	return NewSdkError("Harness skills must be agents.LocalSkillBundle, agents.RegistrySkill, " +
		"agents.SandboxWorkspaceSkills or agents.all_registry_skills()")
}
