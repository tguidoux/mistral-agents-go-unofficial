package app

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// The agent surface `agents info` shows, as an aligned tree, then the checks (Python info.py): errors stop the
// agent, warnings do not.

// labelWidth is wide enough for the longest row label, "subagent policy", plus a gap.
const labelWidth = 17

// item is one entry of a section: a name, what follows it on its line, and labelled lines under it.
type item struct {
	name   string
	detail string
	rows   [][2]string
}

// tree renders the sections.
type tree struct{ lines []string }

func (t *tree) blank() {
	if len(t.lines) > 0 && t.lines[len(t.lines)-1] != "" {
		t.lines = append(t.lines, "")
	}
}

func (t *tree) row(label, value string) {
	t.lines = append(t.lines, "  "+pad(label, labelWidth)+value)
}

// section is a row reading "(none)" when empty; otherwise a heading with its items aligned under it.
func (t *tree) section(title string, items []item) {
	if len(items) == 0 {
		t.row(title, "(none)")
		return
	}
	t.blank()
	t.lines = append(t.lines, "  "+title)
	nameWidth := 0
	for _, it := range items {
		if width := utf8.RuneCountInString(it.name); width > nameWidth {
			nameWidth = width
		}
	}
	nameWidth += 3
	for _, it := range items {
		t.lines = append(t.lines, strings.TrimRight("    "+pad(it.name, nameWidth)+it.detail, " "))
		if len(it.rows) == 0 {
			continue
		}
		rowWidth := 0
		for _, row := range it.rows {
			if len(row[0]) > rowWidth {
				rowWidth = len(row[0])
			}
		}
		rowWidth += 3
		indent := strings.Repeat(" ", 4+nameWidth)
		for _, row := range it.rows {
			t.lines = append(t.lines, indent+pad(row[0], rowWidth)+row[1])
		}
	}
	t.blank()
}

func (t *tree) render() string {
	for len(t.lines) > 0 && t.lines[len(t.lines)-1] == "" {
		t.lines = t.lines[:len(t.lines)-1]
	}
	return strings.Join(t.lines, "\n")
}

// RenderInfo is the agent surface as an aligned tree, then the checks.
func RenderInfo(app *AgentApp, errors, warnings []string) string {
	description := app.Description
	t := &tree{}
	t.lines = append(t.lines, fmt.Sprintf("%s  %s", description.Name, description.Model))
	t.blank()
	if description.Description != nil {
		t.row("description", truncate(*description.Description))
	}
	if description.Instructions != nil {
		t.row("instructions", truncate(*description.Instructions))
	}
	sandbox := "executable"
	if description.Sandbox == "NoSandbox" {
		sandbox = "none"
	}
	t.row("sandbox", sandbox)
	tools := make([]item, 0, len(description.Tools))
	for _, tool := range description.Tools {
		tools = append(tools, item{name: tool})
	}
	t.section("tools", tools)
	connectors := make([]item, 0, len(description.Connectors))
	for _, connector := range description.Connectors {
		connectors = append(connectors, item{name: connector})
	}
	t.section("connectors", connectors)
	mcps := make([]item, 0, len(description.MCPs))
	for _, name := range description.MCPs {
		mcps = append(mcps, item{name: name})
	}
	t.section("mcps", mcps)
	skills := make([]item, 0, len(description.Skills))
	for _, skill := range description.Skills {
		skills = append(skills, item{name: skill.Name, detail: truncate(skill.Description)})
	}
	sort.Slice(skills, func(i, j int) bool { return skills[i].name < skills[j].name })
	t.section("skills", skills)
	guardrails := make([]item, 0, len(description.Guardrails))
	for _, guardrail := range description.Guardrails {
		guardrails = append(guardrails, item{name: guardrail})
	}
	t.section("guardrails", guardrails)
	hooks := make([]item, 0, len(description.Hooks))
	for _, hook := range description.Hooks {
		hooks = append(hooks, item{name: hook})
	}
	t.section("hooks", hooks)
	subagents := make([]item, 0, len(description.Subagents))
	for _, subagent := range description.Subagents {
		subagents = append(subagents, item{name: subagent})
	}
	t.section("subagents", subagents)
	t.row("subagent policy", "(none)")
	permissions := string(description.PermissionMode)
	if !description.HasPolicy {
		permissions += " · no policy"
	}
	t.row("permissions", permissions)
	if len(errors) > 0 || len(warnings) > 0 {
		t.blank()
		t.lines = append(t.lines, "  checks")
		for _, err := range errors {
			t.lines = append(t.lines, "    ✗ "+err)
		}
		for _, warning := range warnings {
			t.lines = append(t.lines, "    ⚠ "+warning)
		}
	}
	return t.render()
}

// pad pads text to width terminal cells.
func pad(text string, width int) string {
	if gap := width - utf8.RuneCountInString(text); gap > 0 {
		return text + strings.Repeat(" ", gap)
	}
	return text
}

// truncate flattens text and cuts it at limit characters.
func truncate(text string) string {
	const limit = 80
	flat := strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(flat) <= limit {
		return flat
	}
	runes := []rune(flat)
	return string(runes[:limit-1]) + "…"
}
