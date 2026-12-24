package sources

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
)

// Skills are served as sandbox files, as Python's assembly/sandbox_skills.py does: each declared skill is written
// under /skills/<slug>-<digest>, the skills already in the sandbox are found, and the model loads one with the skill
// tool.

// The limits of one skill (Python MAX_SKILL_*).
const (
	maxSkillMarkdownBytes   = 2 * 1024 * 1024
	maxSkillAssetCount      = 200
	maxSkillAssetBytes      = 256 * 1024
	maxTotalSkillAssetBytes = 1024 * 1024
	maxSkillNameLength      = 64
	skillDigestLength       = 12
	skillEntryFile          = "SKILL.md"
	registryFetchTimeout    = 30 * time.Second
)

// SkillResolver is the file resolver the local runtime writes skills with (Python LOCAL_SKILL_FILE_RESOLVER).
const SkillResolver = "agents-sdk-skills-local"

// ProvisioningError is a declared skill that cannot be turned into a folder the sandbox serves (Python
// SkillProvisioningError).
type ProvisioningError struct{ Message string }

func (e *ProvisioningError) Error() string { return e.Message }

// SkillFile is one file of a local skill.
type SkillFile struct {
	Path       string
	Content    []byte
	Executable bool
}

// RegistrySkill is a pinned skill of the AI Registry.
type RegistrySkill struct {
	ID      string
	Version int
}

// Skills are the skills of a session (Python SandboxSkillFiles).
type Skills struct {
	// Refs are the references the sandbox write resolves, in declaration order.
	Refs []json.RawMessage
	// Workspace says where to look for the skills already in the sandbox.
	Workspace []sandbox.WorkspaceSkillSource
	// Sandbox is the session tree's sandbox.
	Sandbox sandbox.MaterializationSandbox
	// Subagent writes the skills under the child session's own folder of /subagent-skills.
	Subagent bool
}

// skillFolder is one skill resolved to its files (Python SkillFiles).
type skillFolder struct {
	name, description string
	files             map[string][]byte
	executable        map[string]bool
	digest            string
}

func newSkillFolder(name, description string, files map[string][]byte, executable map[string]bool) *skillFolder {
	folder := &skillFolder{name: name, description: description, files: files, executable: executable}
	digest := sha256.New()
	paths := make([]string, 0, len(files))
	for file := range files {
		paths = append(paths, file)
	}
	sort.Strings(paths)
	for _, file := range paths {
		mark := []byte("-")
		if executable[file] {
			mark = []byte("x")
		}
		for _, value := range [][]byte{[]byte(file), files[file], mark} {
			var size [8]byte
			binary.BigEndian.PutUint64(size[:], uint64(len(value)))
			digest.Write(size[:])
			digest.Write(value)
		}
	}
	folder.digest = hex.EncodeToString(digest.Sum(nil))
	return folder
}

var nonSlugChars = regexp.MustCompile(`[^a-z0-9]+`)

// directory is the skill's folder under the root: content-addressed (Python SkillFiles.directory).
func (f *skillFolder) directory() string {
	slug := strings.Trim(nonSlugChars.ReplaceAllString(strings.ToLower(f.name), "-"), "-")
	if len(slug) > maxSkillNameLength {
		slug = slug[:maxSkillNameLength]
	}
	slug = strings.TrimRight(slug, "-")
	if slug == "" {
		slug = "skill"
	}
	return slug + "-" + f.digest[:skillDigestLength]
}

// localSkills are the local skills by digest: a write names them by digest instead of carrying their bytes (Python
// _LOCAL_SKILLS).
var (
	localSkillsMu sync.Mutex
	localSkills   = map[string]*skillFolder{}
	registerOnce  sync.Once
	registerErr   error
)

// skillRef is one reference a sandbox write resolves (Python _BundleRef and _RegistryRef).
type skillRef struct {
	Kind    string `json:"kind"`
	Digest  string `json:"digest,omitempty"`
	ID      string `json:"id,omitempty"`
	Version int    `json:"version,omitempty"`
}

// writtenSkill is what the resolver reports of each skill it wrote (Python _WrittenSkill).
type writtenSkill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Directory   string `json:"directory"`
}

// SkillDeclaration is one declared skill: a local bundle's files, or a pinned Registry skill.
type SkillDeclaration struct {
	Files    []SkillFile
	Registry *RegistrySkill
}

// PrepareSkills validates the local skills, keeps their bytes in this process and returns the references a
// sandbox write carries (Python skill_file_refs). A bad bundle fails here, before any sandbox opens.
func PrepareSkills(declared []SkillDeclaration) ([]json.RawMessage, error) {
	registerOnce.Do(func() { registerErr = sandbox.RegisterFileResolver(SkillResolver, resolveSkills) })
	if registerErr != nil {
		return nil, registerErr
	}
	var refs []json.RawMessage
	var local []*skillFolder
	for _, declaration := range declared {
		if declaration.Registry != nil {
			encoded, _ := json.Marshal(skillRef{Kind: "registry", ID: declaration.Registry.ID,
				Version: declaration.Registry.Version})
			refs = append(refs, encoded)
			continue
		}
		folder, err := localSkillFolder(declaration.Files)
		if err != nil {
			return nil, &ProvisioningError{Message: "a local skill bundle is not valid: " + err.Error()}
		}
		local = append(local, folder)
		encoded, _ := json.Marshal(skillRef{Kind: "bundle", Digest: folder.digest})
		refs = append(refs, encoded)
	}
	if err := checkSkillNames(local); err != nil {
		return nil, err
	}
	localSkillsMu.Lock()
	for _, folder := range local {
		localSkills[folder.digest] = folder
	}
	localSkillsMu.Unlock()
	return refs, nil
}

// checkSkillNames refuses two skills with one name (Python skill_catalog).
func checkSkillNames(folders []*skillFolder) error {
	counts := map[string]int{}
	for _, folder := range folders {
		counts[folder.name]++
	}
	var duplicates []string
	for name, count := range counts {
		if count > 1 {
			duplicates = append(duplicates, "'"+name+"'")
		}
	}
	if len(duplicates) == 0 {
		return nil
	}
	sort.Strings(duplicates)
	return &ProvisioningError{Message: "more than one skill is named " + strings.Join(duplicates, ", ")}
}

// resolveSkills turns skill references into the files of their folders (Python SkillFileResolver).
func resolveSkills(ctx context.Context, raw json.RawMessage) (sandbox.ResolvedFiles, error) {
	var refs []skillRef
	if err := json.Unmarshal(raw, &refs); err != nil {
		return sandbox.ResolvedFiles{}, err
	}
	var folders []*skillFolder
	for _, ref := range refs {
		switch ref.Kind {
		case "bundle":
			localSkillsMu.Lock()
			folder := localSkills[ref.Digest]
			localSkillsMu.Unlock()
			if folder == nil {
				return sandbox.ResolvedFiles{}, &ProvisioningError{Message: "a local skill is not known to this " +
					"process: declare it in the agent that starts the session"}
			}
			folders = append(folders, folder)
		case "registry":
			folder, err := fetchRegistrySkill(ctx, RegistrySkill{ID: ref.ID, Version: ref.Version})
			if err != nil {
				return sandbox.ResolvedFiles{}, err
			}
			folders = append(folders, folder)
		default:
			return sandbox.ResolvedFiles{}, fmt.Errorf("unknown skill reference %q", ref.Kind)
		}
	}
	if err := checkSkillNames(folders); err != nil {
		return sandbox.ResolvedFiles{}, err
	}
	var resolved sandbox.ResolvedFiles
	written := make([]writtenSkill, 0, len(folders))
	for _, folder := range folders {
		directory := folder.directory()
		paths := make([]string, 0, len(folder.files))
		for file := range folder.files {
			paths = append(paths, file)
		}
		sort.Strings(paths)
		for _, file := range paths {
			resolved.Files = append(resolved.Files, sandbox.ResolvedFile{Path: directory + "/" + file,
				Content: folder.files[file], Executable: folder.executable[file], ReadOnly: true})
		}
		written = append(written, writtenSkill{Name: folder.name, Description: folder.description, Directory: directory})
	}
	resolved.Result, _ = json.Marshal(written)
	return resolved, nil
}

// localSkillFolder validates a local bundle (Python local_skill_folder).
func localSkillFolder(files []SkillFile) (*skillFolder, error) {
	normalized, err := normalizedSkillFiles(files, false)
	if err != nil {
		return nil, err
	}
	markdown, ok := normalized[skillEntryFile]
	if !ok {
		return nil, fmt.Errorf("Local skill is missing %s", skillEntryFile)
	}
	name, description, _, err := parseSkillMarkdown(markdown)
	if err != nil {
		return nil, err
	}
	executable := map[string]bool{}
	for _, file := range files {
		if file.Executable {
			if normalizedPath, err := normalizedSkillFilePath(file.Path); err == nil {
				executable[normalizedPath] = true
			}
		}
	}
	return newSkillFolder(name, description, normalized, executable), nil
}

// normalizedSkillFiles checks the files' paths and sizes (Python _normalized_source_files).
func normalizedSkillFiles(files []SkillFile, disallowEntry bool) (map[string][]byte, error) {
	normalized := map[string][]byte{}
	total, count := 0, 0
	for _, file := range files {
		filePath, err := normalizedSkillFilePath(file.Path)
		if err != nil {
			return nil, err
		}
		if disallowEntry && filePath == skillEntryFile {
			return nil, fmt.Errorf("asset path collides with generated %s", skillEntryFile)
		}
		if _, ok := normalized[filePath]; ok {
			return nil, fmt.Errorf("Duplicate skill file %s", pyfmt.Repr(filePath))
		}
		if filePath == skillEntryFile {
			if len(file.Content) > maxSkillMarkdownBytes {
				return nil, fmt.Errorf("%s exceeds the size limit", skillEntryFile)
			}
		} else {
			count++
			total += len(file.Content)
			if count > maxSkillAssetCount || len(file.Content) > maxSkillAssetBytes {
				return nil, fmt.Errorf("Skill asset %s exceeds the size limit", pyfmt.Repr(filePath))
			}
			if total > maxTotalSkillAssetBytes {
				return nil, errors.New("Skill assets exceed the total size limit")
			}
		}
		normalized[filePath] = file.Content
	}
	return normalized, nil
}

// normalizedSkillFilePath checks one path of a skill (Python normalized_skill_file_path).
func normalizedSkillFilePath(filePath string) (string, error) {
	invalid := fmt.Errorf("Invalid skill file path %s", pyfmt.Repr(filePath))
	if filePath == "" || strings.ContainsAny(filePath, "\x00\\") || strings.HasSuffix(filePath, "/") ||
		strings.HasPrefix(filePath, "/") || slices.Contains(strings.Split(filePath, "/"), "..") {
		return "", invalid
	}
	normalized := path.Clean(filePath)
	if normalized == "" || normalized == "." {
		return "", invalid
	}
	return normalized, nil
}

// parseSkillMarkdown reads a SKILL.md's name, description and body (Python _parse_local_skill_markdown).
func parseSkillMarkdown(markdown []byte) (name, description, body string, err error) {
	if !utf8.Valid(markdown) {
		return "", "", "", fmt.Errorf("%s must be valid UTF-8", skillEntryFile)
	}
	lines := splitLines(string(markdown))
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", "", "", fmt.Errorf("%s must start with YAML frontmatter", skillEntryFile)
	}
	closing := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], " \t\r\n\v\f") == "---" {
			closing = i
			break
		}
	}
	if closing < 0 {
		return "", "", "", fmt.Errorf("%s must close YAML frontmatter", skillEntryFile)
	}
	var metadata any
	if err := yaml.Unmarshal([]byte(strings.Join(lines[1:closing], "\n")), &metadata); err != nil {
		return "", "", "", fmt.Errorf("%s frontmatter is not valid YAML: %v", skillEntryFile, err)
	}
	mapping, ok := metadata.(map[string]any)
	if !ok {
		return "", "", "", fmt.Errorf("%s frontmatter must be a YAML mapping", skillEntryFile)
	}
	body = strings.TrimSpace(strings.Join(lines[closing+1:], "\n"))
	if body == "" {
		return "", "", "", fmt.Errorf("%s metadata or content is invalid", skillEntryFile)
	}
	name, nameOK := mapping["name"].(string)
	description, descriptionOK := mapping["description"].(string)
	_, nameSet := mapping["name"]
	_, descriptionSet := mapping["description"]
	if (nameSet && !nameOK) || (descriptionSet && !descriptionOK) || !isSkillName(name) ||
		strings.TrimSpace(description) == "" {
		return "", "", "", fmt.Errorf("Invalid skill metadata for %s", pyValueRepr(mapping["name"]))
	}
	return name, description, body, nil
}

// splitLines is Python str.splitlines.
func splitLines(text string) []string {
	var lines []string
	start := 0
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case '\n', '\v', '\f', '\x1c', '\x1d', '\x1e', '\x85', '\u2028', '\u2029':
			lines = append(lines, string(runes[start:i]))
			start = i + 1
		case '\r':
			lines = append(lines, string(runes[start:i]))
			if i+1 < len(runes) && runes[i+1] == '\n' {
				i++
			}
			start = i + 1
		}
	}
	if start < len(runes) {
		lines = append(lines, string(runes[start:]))
	}
	return lines
}

// isSkillName is an Agent Skill name, or a namespace:name alias (Python _is_skill_name).
func isSkillName(value string) bool {
	qualifier, name, qualified := strings.Cut(value, ":")
	if !qualified {
		return isUnqualifiedSkillName(value)
	}
	if strings.Contains(name, ":") || qualifier == "" {
		return false
	}
	for _, r := range qualifier {
		if !(isASCIIAlnum(r) || strings.ContainsRune("-._$", r)) {
			return false
		}
	}
	return isUnqualifiedSkillName(name)
}

func isUnqualifiedSkillName(value string) bool {
	if value == "" {
		return false
	}
	for _, segment := range strings.Split(value, "-") {
		if segment == "" {
			return false
		}
		for _, r := range segment {
			if !isASCIIAlnum(r) {
				return false
			}
		}
	}
	return true
}

func isASCIIAlnum(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// pyValueRepr is Python repr of a YAML value: a string, None, or the value as Python prints it.
func pyValueRepr(value any) string {
	switch v := value.(type) {
	case nil:
		return "None"
	case string:
		return pyfmt.Repr(v)
	case bool:
		if v {
			return "True"
		}
		return "False"
	}
	return fmt.Sprint(value)
}

// fetchRegistrySkill reads one version of a Registry skill and turns it into a folder (Python
// _fetch_registry_skill and registry_skill_files).
func fetchRegistrySkill(ctx context.Context, reference RegistrySkill) (*skillFolder, error) {
	label := fmt.Sprintf("registry skill %s (version %d)", reference.ID, reference.Version)
	client, err := mistral.New()
	if err != nil {
		return nil, &ProvisioningError{Message: fmt.Sprintf("%s cannot be read: %v", label, err)}
	}
	fetchCtx, cancel := context.WithTimeout(ctx, registryFetchTimeout)
	defer cancel()
	version := reference.Version
	skill, err := client.GetSkill(fetchCtx, reference.ID, &version)
	var status *mistral.APIStatusError
	switch {
	case errors.As(err, &status) && status.StatusCode == http.StatusUnauthorized:
		return nil, &ProvisioningError{Message: label + " cannot be read (HTTP 401): the Mistral API rejected the " +
			"API key. Set MISTRAL_API_KEY or MISTRAL_CLIENT_API_KEY to a valid key."}
	case errors.As(err, &status) && (status.StatusCode == http.StatusForbidden || status.StatusCode == http.StatusNotFound):
		return nil, &ProvisioningError{Message: fmt.Sprintf("%s cannot be read (HTTP %d). Check that the skill ID "+
			"and version exist, and that the skill is shared with the workspace of the credentials that read it.",
			label, status.StatusCode)}
	case err != nil && fetchCtx.Err() != nil && ctx.Err() == nil:
		return nil, &ProvisioningError{Message: fmt.Sprintf("%s was not read within %d seconds. Check the network "+
			"connection to the Mistral API, then start the Session again.", label, int(registryFetchTimeout.Seconds()))}
	case err != nil:
		return nil, err
	}
	return registrySkillFolder(reference, skill)
}

// registrySkillFolder turns one Registry skill version into the folder of a local skill (Python
// registry_skill_files and registry_skill_folder).
func registrySkillFolder(reference RegistrySkill, skill *mistral.Skill) (*skillFolder, error) {
	label := "registry skill " + reference.ID
	if skill.Definition == nil || skill.Version == nil {
		return nil, &ProvisioningError{Message: label + " has no version or definition"}
	}
	if !strings.EqualFold(skill.ID, reference.ID) || *skill.Version != reference.Version {
		return nil, &ProvisioningError{Message: fmt.Sprintf("%s v%d was requested, but the Registry returned %s v%d",
			label, reference.Version, skill.ID, *skill.Version)}
	}
	invalid := func(err error) error {
		return &ProvisioningError{Message: fmt.Sprintf("%s v%d is not valid: %v", label, *skill.Version, err)}
	}
	definition := skill.Definition
	if strings.TrimSpace(definition.Description) == "" || strings.TrimSpace(definition.Body) == "" {
		return nil, invalid(fmt.Errorf("Skill %s is missing required content", reference.ID))
	}
	if utf8.RuneCountInString(definition.Description) > 1024 {
		return nil, invalid(fmt.Errorf("Skill %s description exceeds 1024 characters", reference.ID))
	}
	name := normalizedSkillName(skill.Name, reference.ID)
	var assets []SkillFile
	executable := map[string]bool{}
	for assetPath, asset := range definition.Assets {
		var content []byte
		switch {
		case asset.RawContent != nil:
			decoded, err := base64.StdEncoding.DecodeString(*asset.RawContent)
			if err != nil {
				return nil, invalid(err)
			}
			content = decoded
		case asset.TextContent != nil:
			content = []byte(*asset.TextContent)
		}
		assets = append(assets, SkillFile{Path: assetPath, Content: content})
		if asset.IsExecutable {
			normalized, err := normalizedSkillFilePath(assetPath)
			if err != nil {
				return nil, invalid(err)
			}
			executable[normalized] = true
		}
	}
	files, err := normalizedSkillFiles(assets, true)
	if err != nil {
		return nil, invalid(err)
	}
	description := strings.TrimSpace(definition.Description)
	quoted := pyJSONString(description)
	markdown := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n%s\n", name, quoted,
		strings.TrimRight(definition.Body, " \t\r\n\v\f"))
	if len(markdown) > maxSkillMarkdownBytes {
		return nil, invalid(fmt.Errorf("%s for skill %s exceeds the size limit", skillEntryFile, pyfmt.Repr(name)))
	}
	files[skillEntryFile] = []byte(markdown)
	return newSkillFolder(name, description, files, executable), nil
}

// normalizedSkillName is the name a Registry skill is served under (Python _normalized_skill_name).
func normalizedSkillName(name, identifier string) string {
	for _, candidate := range []string{name, "skill-" + strings.ReplaceAll(identifier, "-", "")} {
		normalized := strings.Trim(nonSlugChars.ReplaceAllString(strings.ToLower(strings.TrimSpace(candidate)), "-"), "-")
		if len(normalized) > maxSkillNameLength {
			normalized = normalized[:maxSkillNameLength]
		}
		normalized = strings.TrimRight(normalized, "-")
		if normalized != "" {
			return normalized
		}
	}
	return "skill"
}

// pyJSONString is Python json.dumps(value, ensure_ascii=False).
func pyJSONString(value string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range value {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// skillEntry is one skill of a session's catalog (Python MaterializedSkillDefinition).
type skillEntry struct {
	name, description, path string
}

// provision writes the declared skills into the sandbox, then finds the ones already there (Python
// SandboxSkillFiles.provision).
func (s *Skills) provision(ctx context.Context, sessionID string) ([]skillEntry, error) {
	files := sandbox.SkillFiles{Resolver: SkillResolver, Refs: s.Refs}
	root := sandbox.SkillsRoot
	if s.Subagent {
		root = path.Join(sandbox.SubagentSkillsRoot, sandbox.StableSlug(sessionID))
	}
	written, err := files.Write(ctx, s.Sandbox, root)
	if err != nil {
		return nil, err
	}
	var catalog []skillEntry
	if len(written.SourceResult) > 0 {
		var skills []writtenSkill
		if err := json.Unmarshal(written.SourceResult, &skills); err != nil {
			return nil, err
		}
		for _, skill := range skills {
			catalog = append(catalog, skillEntry{name: skill.Name, description: skill.Description,
				path: path.Join(written.Root, skill.Directory, skillEntryFile)})
		}
	}
	if len(s.Workspace) == 0 {
		return catalog, nil
	}
	found, err := sandbox.FindWorkspaceSkills(ctx, s.Sandbox, s.Workspace)
	if err != nil {
		return catalog, nil
	}
	taken := map[string]bool{}
	for _, entry := range catalog {
		taken[entry.name] = true
	}
	for _, skill := range found.Skills {
		head := skill.Head
		if len(head) == sandbox.WorkspaceSkillHeadBytes {
			head = trimIncompleteRune(head)
		}
		normalized := map[string][]byte{skillEntryFile: head}
		name, description, _, err := parseSkillMarkdown(normalized[skillEntryFile])
		if err != nil || utf8.RuneCountInString(description) > sandbox.MaxWorkspaceSkillDescriptionLength ||
			taken[name] {
			continue
		}
		taken[name] = true
		catalog = append(catalog, skillEntry{name: name, description: description, path: skill.Path})
	}
	return catalog, nil
}

// trimIncompleteRune drops a UTF-8 character the read cut in two.
func trimIncompleteRune(head []byte) []byte {
	for i := 1; i <= 3 && i <= len(head); i++ {
		if utf8.RuneStart(head[len(head)-i]) {
			if !utf8.FullRune(head[len(head)-i:]) {
				return head[:len(head)-i]
			}
			break
		}
	}
	return head
}

// The skill tool and the prompt (Python the core's skill tool and system prompt).
const (
	skillToolID          = "skill.read"
	skillToolDescription = "Load a specialized skill that provides domain-specific instructions and workflows. When " +
		"a task matches one of the available skills listed in your system prompt, call this tool with the exact skill " +
		"name to load the full skill instructions. Only listed names are valid. Call exactly with " +
		`{"name":"<exact name>"}; no other argument keys are accepted.`
	skillToolSchema = `{"type": "object", "additionalProperties": false, "properties": {"name": {"type": "string", ` +
		`"description": "The exact name of the skill to load from the available skills.", "minLength": 1}}, ` +
		`"required": ["name"]}`
	skillsLead = "Find relevant skills with the `skill` tool, discover additional tools with " +
		"`search_tool_functions`, and call them using `run_typescript`."
	skillsSection = "## Available Skills\n\nSkills contain task-specific instructions. When a request matches a " +
		"skill description, proactively call the `skill` tool with its exact name before starting the task, then " +
		"follow the loaded instructions. If that skill's full instructions are already present in the current " +
		"context, follow them without calling `skill` again. Load every skill that materially applies.\n\nCall " +
		"`skill` only with a name listed in `<available-skills>`. Connector names and unlisted names in skill " +
		"instructions are not skills.\n\nLoad a skill only with `skill`, never by reading its root `SKILL.md` path " +
		"with `read_file`. A listed skill's files may not exist until `skill` loads it. After loading, use " +
		"`read_file` only for support or reference files mentioned by the loaded skill."
	unknownSkillGuidance = "Use an exact name from the available skills below. Connector names and unlisted names " +
		"in skill instructions are not skills."
)

// skillsCatalog is the <available-skills> block of the system prompt.
func skillsCatalog(catalog []skillEntry) string {
	var b strings.Builder
	b.WriteString("<available-skills>")
	for _, entry := range catalog {
		b.WriteString("\n  <skill>\n    <name>")
		b.WriteString(escapeXML(entry.name))
		b.WriteString("</name>\n    <description>")
		b.WriteString(escapeXML(entry.description))
		b.WriteString("</description>\n  </skill>")
	}
	b.WriteString("\n</available-skills>")
	return b.String()
}

func escapeXML(text string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
}

// skillTool loads one skill of the catalog (Python SkillReadHandler).
func (s *Skills) skillTool(catalog func() []skillEntry) *harness.ToolSpec {
	return &harness.ToolSpec{ID: skillToolID, ModelName: "skill", Kind: "builtin", Description: skillToolDescription,
		InputSchema: json.RawMessage(skillToolSchema),
		Run: func(ctx context.Context, call harness.ToolInvocation) harness.ToolOutcome {
			var arguments struct {
				Name string `json:"name"`
			}
			if err := strictDecode(call.Arguments, &arguments); err != nil || arguments.Name == "" {
				return harness.ErrorOutcome("invalid_arguments", "skill requires a skill name")
			}
			entries := catalog()
			var entry *skillEntry
			for i := range entries {
				if entries[i].name == arguments.Name {
					entry = &entries[i]
				}
			}
			if entry == nil {
				return harness.ErrorOutcome(harness.CodeInvalidToolCall, unknownSkillMessage(arguments.Name, entries))
			}
			read, err := s.Sandbox.ReadFile(ctx, sandbox.ReadFileRequest{Path: entry.path, MaxBytes: maxSkillMarkdownBytes})
			if err != nil {
				return harness.ErrorOutcome("skill_read_failed", "Could not read materialized skill: "+arguments.Name)
			}
			if !utf8.Valid(read.Content) {
				return harness.ErrorOutcome("invalid_skill_content", "Skill file is not valid UTF-8: "+arguments.Name)
			}
			return harness.ToolOutcome{Content: harness.TextContent("Skill path: " + entry.path + "\n\n" +
				string(read.Content))}
		}}
}

// unknownSkillMessage tells the model a name is not a skill, with the closest one.
func unknownSkillMessage(name string, entries []skillEntry) string {
	quote := func(value string) string { encoded, _ := json.Marshal(value); return string(encoded) }
	message := "Skill " + quote(name) + " is not available."
	names := make([]string, len(entries))
	best, bestScore := "", -1.0
	for i, entry := range entries {
		names[i] = quote(entry.name)
		if score := similarity(strings.ToLower(name), strings.ToLower(entry.name)); score > bestScore {
			best, bestScore = entry.name, score
		}
	}
	if best != "" {
		message += " Did you mean: " + quote(best) + "?"
	}
	return message + " " + unknownSkillGuidance + " Available skills: " + strings.Join(names, ", ") + "."
}
