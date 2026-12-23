package sandbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// The skills already in a sandbox (Python assembly/workspace_skills.py): one program runs in the sandbox and
// returns, for each candidate SKILL.md, only what the catalog needs, so its result stays small whatever the size
// of the skills.

// The limits of the search (Python MAX_WORKSPACE_SKILL_*).
const (
	// MaxWorkspaceSkills is how many skills the catalog serves: every skill puts its name and description in the
	// system prompt.
	MaxWorkspaceSkills = 64
	// MaxWorkspaceSkillCandidates is how many SKILL.md files the search reads, valid or not.
	MaxWorkspaceSkillCandidates = 256
	// WorkspaceSkillHeadBytes is the most the search reads of one SKILL.md.
	WorkspaceSkillHeadBytes = 8 * 1024
	// MaxWorkspaceSkillHeadsBytes is the most the search returns in all.
	MaxWorkspaceSkillHeadsBytes = 512 * 1024
	// MaxWorkspaceSkillFileBytes is the largest SKILL.md served.
	MaxWorkspaceSkillFileBytes = 512 * 1024
	// MaxWorkspaceSkillDescriptionLength is the Agent Skills limit on a description.
	MaxWorkspaceSkillDescriptionLength = 1024
	// findWorkspaceSkillsTimeoutSeconds bounds the search.
	findWorkspaceSkillsTimeoutSeconds = 60
)

// FindWorkspaceSkillsProgram is the program the search runs in the sandbox (Python _FIND_WORKSPACE_SKILLS_PROGRAM).
const FindWorkspaceSkillsProgram = `
import base64, json, os, sys

root, dirs = sys.argv[1], json.loads(sys.argv[2])
limit, head_bytes, heads_bytes, file_bytes = map(int, sys.argv[3:7])
root_real = os.path.realpath(root)


def folders(path):
    try:
        with os.scandir(path) as entries:
            return sorted(entry.path for entry in entries if not entry.name.startswith(".") and entry.is_dir())
    except OSError:
        return []


def head(path):
    data, state = b"", "start"
    with open(path, "rb") as file:
        while len(data) < head_bytes:
            line = file.readline(head_bytes - len(data))
            if not line:
                break
            data += line
            text = line.strip()
            if state == "start":
                if text != b"---":
                    break
                state = "frontmatter"
            elif state == "frontmatter":
                if text == b"---":
                    state = "body"
            elif text:
                break
    return data


def report(truncated):
    print(json.dumps({"skills": found, "skipped": skipped, "truncated": truncated}))
    sys.exit()


def skip(path, reason):
    if len(skipped) < limit:
        skipped.append({"path": path, "reason": reason})


repositories = [path for path in folders(root) if os.path.exists(os.path.join(path, ".git"))]
found, skipped, seen, total = [], [], set(), 0
for project in [root, *repositories]:
    for skills_dir in dirs:
        for folder in folders(os.path.join(project, skills_dir)):
            entry = os.path.join(folder, "SKILL.md")
            real = os.path.realpath(entry)
            if real in seen or not os.path.isfile(real):
                continue
            seen.add(real)
            if os.path.commonpath([root_real, real]) != root_real:
                skip(entry, "it links outside " + root)
                continue
            try:
                if os.stat(real).st_size > file_bytes:
                    skip(entry, "it is larger than " + str(file_bytes) + " bytes")
                    continue
                if len(found) == limit:
                    report(True)
                data = head(real)
            except OSError as error:
                skip(entry, "it cannot be read: " + error.strerror)
                continue
            total += len(data)
            if total > heads_bytes:
                report(True)
            found.append({"path": entry, "head": base64.b64encode(data).decode("ascii")})
report(False)
`

// FoundSkill is one SKILL.md the search found: its path in the sandbox and the head of its content.
type FoundSkill struct {
	Path string
	Head []byte
}

// SkippedSkill is one candidate the search skipped, and why.
type SkippedSkill struct {
	Path   string
	Reason string
}

// FoundSkills is what the search returned.
type FoundSkills struct {
	Skills    []FoundSkill
	Skipped   []SkippedSkill
	Truncated bool
}

// WorkspaceSkillSearchError says the search did not run, or returned an unusable result (Python
// WorkspaceSkillSearchError).
type WorkspaceSkillSearchError struct{ Message string }

func (e *WorkspaceSkillSearchError) Error() string { return e.Message }

// SkillSearcher is the sandbox the search runs in.
type SkillSearcher interface {
	WorkspaceOf(ctx context.Context) (string, error)
	Execute(ctx context.Context, request ExecuteRequest) (ExecuteResult, error)
}

// WorkspaceSkillSource names where to look: a root ("" for the workspace) and the skill directories under it.
type WorkspaceSkillSource struct {
	Root string
	Dirs []string
}

// FindWorkspaceSkills returns the SKILL.md files already in the sandbox under each source, at most
// MaxWorkspaceSkills of them, and the candidates it skipped.
func FindWorkspaceSkills(ctx context.Context, sandbox SkillSearcher, sources []WorkspaceSkillSource) (FoundSkills, error) {
	var all FoundSkills
	seen := map[string]bool{}
	for _, source := range sources {
		root := source.Root
		if root == "" {
			workspace, err := sandbox.WorkspaceOf(ctx)
			if err != nil {
				return FoundSkills{}, err
			}
			if workspace == "" {
				return FoundSkills{}, &WorkspaceSkillSearchError{Message: "a sandbox that holds files has a workspace"}
			}
			root = workspace
		}
		dirs := source.Dirs
		if len(dirs) == 0 {
			dirs = []string{".agents/skills", ".vibe/skills"}
		}
		found, err := findSkillEntries(ctx, sandbox, root, dirs)
		if err != nil {
			return FoundSkills{}, err
		}
		all.Skipped = append(all.Skipped, found.Skipped...)
		for _, skill := range found.Skills {
			if len(all.Skills) == MaxWorkspaceSkills {
				all.Skipped = append(all.Skipped, SkippedSkill{Path: skill.Path,
					Reason: fmt.Sprintf("only the first %d skills are served", MaxWorkspaceSkills)})
				return all, nil
			}
			if seen[skill.Path] {
				continue
			}
			seen[skill.Path] = true
			all.Skills = append(all.Skills, skill)
		}
		if found.Truncated {
			all.Skipped = append(all.Skipped, SkippedSkill{Path: root,
				Reason: "the search stopped at its limit, so later SKILL.md files were not read"})
		}
	}
	return all, nil
}

func findSkillEntries(ctx context.Context, sandbox SkillSearcher, root string, dirs []string) (FoundSkills, error) {
	encodedDirs, _ := json.Marshal(dirs)
	result, err := sandbox.Execute(ctx, ExecuteRequest{
		Command: ShellJoin("python3", "-I", "-c", FindWorkspaceSkillsProgram, root, string(encodedDirs),
			fmt.Sprint(MaxWorkspaceSkillCandidates), fmt.Sprint(WorkspaceSkillHeadBytes),
			fmt.Sprint(MaxWorkspaceSkillHeadsBytes), fmt.Sprint(MaxWorkspaceSkillFileBytes)),
		OperationName:  "find_workspace_skills",
		Arguments:      map[string]json.RawMessage{"root": rawJSON(root), "dirs": rawJSON(dirs)},
		Cwd:            root,
		TimeoutSeconds: findWorkspaceSkillsTimeoutSeconds,
		RetryMode:      RetrySafe,
	})
	if err != nil {
		return FoundSkills{}, err
	}
	if result.ExitCode != 0 {
		return FoundSkills{}, &WorkspaceSkillSearchError{Message: fmt.Sprintf(
			"looking for skills under %s failed with exit code %d: %s", root, result.ExitCode, strings.TrimSpace(result.Stderr))}
	}
	var found struct {
		Skills []struct {
			Path string `json:"path"`
			Head string `json:"head"`
		} `json:"skills"`
		Skipped   []SkippedSkill `json:"skipped"`
		Truncated bool           `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(result.Stdout), &found); err != nil {
		return FoundSkills{}, &WorkspaceSkillSearchError{Message: fmt.Sprintf(
			"looking for skills under %s returned output that is not a list of skills", root)}
	}
	out := FoundSkills{Skipped: found.Skipped, Truncated: found.Truncated}
	for _, skill := range found.Skills {
		head, err := base64.StdEncoding.DecodeString(skill.Head)
		if err != nil {
			return FoundSkills{}, &WorkspaceSkillSearchError{Message: fmt.Sprintf(
				"looking for skills under %s returned output that is not a list of skills", root)}
		}
		out.Skills = append(out.Skills, FoundSkill{Path: skill.Path, Head: head})
	}
	return out, nil
}
