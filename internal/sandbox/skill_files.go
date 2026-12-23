package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
)

// The skills of one agent, written into each session's sandbox (Python assembly/sandbox_skills.py).

// The roots the skills are written to (Python SKILLS_ROOT and SUBAGENT_SKILLS_ROOT).
const (
	// SkillsRoot holds the skills of the root session.
	SkillsRoot = "/skills"
	// SubagentSkillsRoot holds the skills a child session declares, each under its own folder.
	SubagentSkillsRoot = "/subagent-skills"
)

// SkillFiles writes an agent's declared skills into a session's sandbox, from references a registered resolver
// reads (Python SandboxSkillFiles). The catalog of what it wrote is the resolver's result.
type SkillFiles struct {
	// Resolver is the name of the file resolver that reads the skills' references.
	Resolver string
	// Refs are the references of the root's skills.
	Refs []json.RawMessage
	// Workspace says where the root looks for the skills already in its sandbox.
	Workspace []WorkspaceSkillSource
}

// Provision writes the root's skills into the sandbox, then finds the ones already there (Python provision).
// A write that fails for a reason other than a bad skill definition leaves the session without these skills
// rather than failing it.
func (f *SkillFiles) Provision(ctx context.Context, sandbox MaterializationSandbox) (ProvisionedSkills, error) {
	provisioned, err := f.Write(ctx, sandbox, SkillsRoot)
	if err != nil {
		return ProvisionedSkills{}, err
	}
	if len(f.Workspace) > 0 {
		found, err := FindWorkspaceSkills(ctx, sandbox, f.Workspace)
		if err != nil {
			slog.Warn("agents_sdk workspace skill discovery unavailable", "operation", "workspace_catalog",
				"reason", errorTypeName(err))
			return provisioned, nil
		}
		for _, skipped := range found.Skipped {
			slog.Warn("Skipped a sandbox workspace skill", "path", skipped.Path, "reason", skipped.Reason)
		}
		provisioned.Found = found.Skills
	}
	return provisioned, nil
}

// ProvisionedSkills is what a provisioning wrote and found.
type ProvisionedSkills struct {
	// Root is where the declared skills were written, or "" when there are none.
	Root string
	// SourceResult is what the resolver reported about them, or nil.
	SourceResult json.RawMessage
	// Found are the SKILL.md files already in the sandbox.
	Found []FoundSkill
}

// Write writes the declared skills under root, replacing what was there, and returns where (Python _write).
func (f *SkillFiles) Write(ctx context.Context, sandbox MaterializationSandbox, root string) (ProvisionedSkills, error) {
	if len(f.Refs) == 0 {
		return ProvisionedSkills{}, nil
	}
	refs, err := json.Marshal(f.Refs)
	if err != nil {
		return ProvisionedSkills{}, err
	}
	written, err := sandbox.WriteFiles(ctx, WriteFilesRequest{Root: root, Replace: true,
		Source: FileSource{Resolver: f.Resolver, Refs: refs}})
	if err != nil {
		return ProvisionedSkills{}, err
	}
	return ProvisionedSkills{Root: written.Root, SourceResult: written.SourceResult}, nil
}

// Rewrite writes the declared skills again into a new sandbox, at the paths catalog (name to sandbox path) already
// names (Python rewrite). Unlike the first write, a failure raises: the sandbox is not ready without its skills.
func (f *SkillFiles) Rewrite(ctx context.Context, sandbox MaterializationSandbox, catalog map[string]string) error {
	if len(catalog) == 0 {
		return nil
	}
	refs := make([]json.RawMessage, 0, len(f.Refs))
	for _, ref := range f.Refs {
		var kind struct {
			Kind string `json:"kind"`
		}
		_ = json.Unmarshal(ref, &kind)
		if kind.Kind == "all_registry" {
			continue
		}
		refs = append(refs, ref)
	}
	// A catalog saved before the sandbox's files root moved names the skills under the previous root.
	root := SkillsRoot
	for _, skillPath := range catalog {
		if previous := PreviousFilesFolder(skillPath); previous != "" {
			root = previous
			break
		}
	}
	saved := *f
	saved.Refs = refs
	if _, err := saved.Write(ctx, sandbox, root); err != nil {
		return err
	}
	for name, expected := range catalog {
		if !PathsOverlap(path.Dir(expected), root) {
			return fmt.Errorf("the sandbox wrote skill %q under %s, not at %s, where this Session's skill catalog "+
				"reads it", name, root, expected)
		}
	}
	return nil
}

func errorTypeName(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf("%T", err)
}
