package mistral

import (
	"context"
	"net/http"
	"strconv"
)

// Skill is one version of an AI Registry skill (Python `client.beta.skills.get_async` answer, `models.Skill`).
type Skill struct {
	ID            string           `json:"id"`
	Name          string           `json:"name"`
	Version       *int             `json:"version,omitempty"`
	LatestVersion *int             `json:"latestVersion,omitempty"`
	Aliases       []string         `json:"aliases,omitempty"`
	Notes         string           `json:"notes,omitempty"`
	SharingScope  string           `json:"sharingScope,omitempty"`
	CreatedAt     string           `json:"createdAt,omitempty"`
	UpdatedAt     string           `json:"updatedAt,omitempty"`
	Definition    *SkillDefinition `json:"definition,omitempty"`
}

// SkillDefinition is the versioned content of a skill.
type SkillDefinition struct {
	Description string                `json:"description,omitempty"`
	Body        string                `json:"body,omitempty"`
	Assets      map[string]SkillAsset `json:"assets,omitempty"`
}

// SkillAsset is one file of a skill: RawContent (base64) or TextContent (Python `RawContent | TextContent`).
type SkillAsset struct {
	RawContent   *string `json:"rawContent,omitempty"`
	TextContent  *string `json:"textContent,omitempty"`
	IsExecutable bool    `json:"isExecutable,omitempty"`
}

// GetSkill returns a skill version (GET /v2/skills/{skill_id}); a nil version returns the default one.
func (c *Client) GetSkill(ctx context.Context, skillID string, version *int, opts ...RequestOption) (*Skill, error) {
	if version != nil {
		opts = append([]RequestOption{WithQuery("version", strconv.Itoa(*version))}, opts...)
	}
	var skill Skill
	if err := c.Do(ctx, http.MethodGet, "/v2/skills/"+PathEscape(skillID), nil, &skill, opts...); err != nil {
		return nil, err
	}
	return &skill, nil
}
