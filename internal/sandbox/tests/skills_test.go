package tests

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
)

// TestFindWorkspaceSkillsOnHost runs the search program on the host sandbox.
func TestFindWorkspaceSkillsOnHost(t *testing.T) {
	manager := newHost(t)
	workspace, err := manager.WorkspaceOf(context.Background())
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".agents", "skills", "alpha"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, ".agents", "skills", "alpha", "SKILL.md"),
		[]byte("---\nname: alpha\ndescription: The alpha skill\n---\n\nBody line.\nmore\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, "repo", ".vibe", "skills", "beta"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "repo", ".git"), []byte("gitdir: x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "repo", ".vibe", "skills", "beta", "SKILL.md"),
		[]byte("no frontmatter here\n"), 0o644))

	found, err := sandbox.FindWorkspaceSkills(context.Background(), manager, []sandbox.WorkspaceSkillSource{{}})
	require.NoError(t, err)
	require.Len(t, found.Skills, 2)
	paths := []string{found.Skills[0].Path, found.Skills[1].Path}
	assert.Contains(t, paths, filepath.Join(workspace, ".agents", "skills", "alpha", "SKILL.md"))
	assert.Contains(t, paths, filepath.Join(workspace, "repo", ".vibe", "skills", "beta", "SKILL.md"))
	for _, skill := range found.Skills {
		if filepath.Base(filepath.Dir(skill.Path)) == "alpha" {
			assert.True(t, len(skill.Head) < 8192)
			assert.Contains(t, string(skill.Head), "name: alpha")
			assert.Contains(t, string(skill.Head), "Body line.")
			assert.NotContains(t, string(skill.Head), "more")
		}
	}
	assert.False(t, found.Truncated)
}

// TestSkillFilesProvisionWritesDeclaredSkills writes a declared skill and finds one already there.
func TestSkillFilesProvisionWritesDeclaredSkills(t *testing.T) {
	manager := newHost(t)
	workspace, err := manager.WorkspaceOf(context.Background())
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".agents", "skills", "existing"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, ".agents", "skills", "existing", "SKILL.md"),
		[]byte("---\nname: existing\ndescription: Already there\n---\n"), 0o644))

	resolver := "test-skill-files-" + t.Name()
	require.NoError(t, sandbox.RegisterFileResolver(resolver, func(_ context.Context, refs json.RawMessage) (sandbox.ResolvedFiles, error) {
		var refsIn []map[string]string
		require.NoError(t, json.Unmarshal(refs, &refsIn))
		require.Len(t, refsIn, 1)
		files := []sandbox.ResolvedFile{{Path: "declared/SKILL.md", Content: []byte("---\nname: declared\n---\n")}}
		return sandbox.ResolvedFiles{Files: files, Result: json.RawMessage(`{"written":["declared"]}`)}, nil
	}))
	ref, _ := json.Marshal(map[string]string{"kind": "local", "name": "declared"})
	files := &sandbox.SkillFiles{Resolver: resolver, Refs: []json.RawMessage{ref},
		Workspace: []sandbox.WorkspaceSkillSource{{}}}
	provisioned, err := files.Provision(context.Background(), manager)
	require.NoError(t, err)
	require.NotEmpty(t, provisioned.Root)
	written, err := os.ReadFile(filepath.Join(provisioned.Root, "declared", "SKILL.md"))
	require.NoError(t, err)
	assert.Contains(t, string(written), "name: declared")
	assert.JSONEq(t, `{"written":["declared"]}`, string(provisioned.SourceResult))
	assert.Len(t, provisioned.Found, 1)
	assert.Equal(t, filepath.Join(workspace, ".agents", "skills", "existing", "SKILL.md"), provisioned.Found[0].Path)

	// A rewrite checks the skills land where the catalog reads them.
	require.NoError(t, files.Rewrite(context.Background(), manager, map[string]string{"declared": "/skills/declared/SKILL.md"}))
	assert.Error(t, files.Rewrite(context.Background(), manager, map[string]string{"declared": "/elsewhere/SKILL.md"}))
}
