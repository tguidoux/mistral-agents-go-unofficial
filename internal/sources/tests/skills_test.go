package tests

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sources"
)

func skill(markdown string) sources.SkillDeclaration {
	return sources.SkillDeclaration{Files: []sources.SkillFile{{Path: "SKILL.md", Content: []byte(markdown)}}}
}

func TestLocalSkillMarkdownIsCheckedAsPython(t *testing.T) {
	// The messages are Python's _parse_local_skill_markdown's, after the bundle prefix.
	cases := map[string]string{
		"no front":                                    "SKILL.md must start with YAML frontmatter",
		"---\nname: x\n":                              "SKILL.md must close YAML frontmatter",
		"---\n- a\n---\nbody":                         "SKILL.md frontmatter must be a YAML mapping",
		"---\nname: a\ndescription: d\n---\n\n":       "SKILL.md metadata or content is invalid",
		"---\nname: Bad_Name\ndescription: d\n---\nb": "Invalid skill metadata for 'Bad_Name'",
		"---\nname: bad\n---\n\nBody\n":               "Invalid skill metadata for 'bad'",
		"---\ndescription: d\n---\nb":                 "Invalid skill metadata for None",
		"---\nname: [\n---\nb":                        "SKILL.md frontmatter is not valid YAML: ",
	}
	for markdown, want := range cases {
		_, err := sources.PrepareSkills([]sources.SkillDeclaration{skill(markdown)})
		var provisioning *sources.ProvisioningError
		require.ErrorAs(t, err, &provisioning, markdown)
		assert.Contains(t, provisioning.Message, "a local skill bundle is not valid: "+want, markdown)
	}
	_, err := sources.PrepareSkills([]sources.SkillDeclaration{skill("---\nname: ns:my-skill\ndescription: d\n---\nb")})
	assert.NoError(t, err)
}

func TestLocalSkillFilesAreChecked(t *testing.T) {
	valid := "---\nname: a\ndescription: d\n---\nbody"
	for path, want := range map[string]string{
		"../x":       "Invalid skill file path '../x'",
		"/x":         "Invalid skill file path '/x'",
		"dir/":       "Invalid skill file path 'dir/'",
		"a\\b":       "Invalid skill file path 'a\\\\b'",
		"./SKILL.md": "Duplicate skill file 'SKILL.md'",
	} {
		declaration := skill(valid)
		declaration.Files = append(declaration.Files, sources.SkillFile{Path: path, Content: []byte("x")})
		_, err := sources.PrepareSkills([]sources.SkillDeclaration{declaration})
		require.Error(t, err, path)
		assert.Contains(t, err.Error(), want, path)
	}
	_, err := sources.PrepareSkills([]sources.SkillDeclaration{skill(valid), skill(valid + "\nmore")})
	require.Error(t, err)
	assert.Equal(t, "more than one skill is named 'a'", err.Error())
}
