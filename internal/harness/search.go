package harness

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// search_tool_functions, as the Python harness core (mistralai-vibe-harness 0.1.35) answers it: a YAML front
// matter then a Markdown body, byte for byte. best_match ranks the catalog with BM25, details gives TypeScript
// declarations, and all_connector_capabilities lists whole connectors (the groups of tools.<group>.<function>).

const (
	searchModeBestMatch = "best_match"
	searchModeDetails   = "details"
	searchModeAll       = "all_connector_capabilities"

	// searchNotice is the message of the info notice a search gives instead of its call and result entries.
	searchNotice = "Searched for relevant tools"

	selfGuidance = "Tools for bounded agent self-coordination, including sleeping while background work continues."
	// agentsSearchGuidance and agentsMessagingSearchGuidance are the agents connector's guidance (prompts
	// agent_tools.search_description and messaging_search_description).
	agentsSearchGuidance = "Start child agents and coordinate their work.\n- spawn: start a child. `name` is one path " +
		"segment, unique for this Session. `message` is its task, sent as its first message: what to do, with what " +
		"inputs, and what to return. `config_name` starts it from a named configuration of list_configs, with that " +
		"configuration's instructions; without `config_name`, give `instructions` written for the child's role. " +
		"spawn returns at once: call `wait` for the result.\n- send_message: a follow-up to a child you already " +
		"started, in this Turn or a later one. The child keeps its context: for more work on the same subject, " +
		"reuse it with send_message instead of spawning a new child. Spawn only for new work.\n- interrupt: stop a " +
		"child's current Turn; the child stays available.\n- list: your children. list_configs: the named " +
		"configurations."
	agentsMessagingSearchGuidance = "Tools to create and coordinate independent agents."

	// sleepDescription is the description of tools.self.sleep.
	sleepDescription = "Pause the program execution for a bounded number of seconds. This cannot be interrupted by " +
		"more input contrary to wait."
)

// sleepOutputSchema is the output schema of tools.self.sleep.
var sleepOutputSchema = json.RawMessage(`{"type":"object","properties":{"seconds":{"type":"number"}},` +
	`"required":["seconds"]}`)

// searchFields are the arguments of search_tool_functions, in the order the schema error lists them.
var searchFields = []string{"mode", "query", "functions", "functionNames", "connectors"}

// searchSummary is what the notice of a search tells: its mode and how many functions it returned.
type searchSummary struct {
	mode      string
	toolCount int
}

// searchFunction is one function of the catalog a search reads.
type searchFunction struct {
	group, name, description string
	input, output            *jsonNode
}

func (f *searchFunction) fullName() string { return f.group + "." + f.name }

// searchCatalog is every function a program reaches, in the order a bare function name resolves: self, agents,
// then the agent's tools in declaration order; and the guidance of the connectors that have one.
type searchCatalog struct {
	functions []*searchFunction
	guidance  map[string]string
}

func (l *loop) searchCatalog() *searchCatalog {
	catalog := &searchCatalog{guidance: map[string]string{}}
	add := func(group, name, description string, input, output json.RawMessage) {
		function := &searchFunction{group: group, name: name, description: description}
		function.input, _ = parseJSONNode(input)
		if len(output) > 0 {
			function.output, _ = parseJSONNode(output)
		}
		catalog.functions = append(catalog.functions, function)
	}
	if l.config.ProgramSleep {
		add("self", "sleep", sleepDescription, sleepInputSchema, sleepOutputSchema)
		catalog.guidance["self"] = selfGuidance
	}
	if l.config.Programmatic && l.agentsEnabled() {
		catalog.guidance["agents"] = agentsMessagingSearchGuidance
		if l.subagentsOffered() {
			catalog.guidance["agents"] = agentsSearchGuidance
		}
	}
	var tools []*ToolSpec
	for _, tool := range l.programmaticTools() {
		if toolGroup(tool.ID) == "agents" {
			tools = append([]*ToolSpec{tool}, tools...)
		} else {
			tools = append(tools, tool)
		}
	}
	for _, tool := range tools {
		add(toolGroup(tool.ID), toolFunction(tool.ID), tool.Description, tool.InputSchema, tool.OutputSchema)
	}
	return catalog
}

// declaration is the function's TypeScript declaration.
func (f *searchFunction) declaration() string {
	return typescriptDeclaration(f.group, f.name, f.description, f.input, f.output)
}

// searchToolFunctions answers a search_tool_functions call: its outcome, and the summary of its notice (nil when
// the arguments are invalid: Python gives no notice then).
func (l *loop) searchToolFunctions(arguments json.RawMessage) (ToolOutcome, *searchSummary) {
	input, invalid := parseSearchArguments(arguments)
	if invalid != "" {
		// The Python harness core reads back an invalid call of a built-in as this envelope.
		var envelope strings.Builder
		envelope.WriteString(`{"result":{"type":"error","error":{"name":"InvalidToolCall","message":`)
		writeJSONString(&envelope, msgSchemaMismatch+invalid)
		envelope.WriteString("}}}")
		return ToolOutcome{Content: TextContent(envelope.String()), IsError: true,
			Error: &ProtocolError{Code: CodeInvalidToolCall, Message: msgSchemaMismatch + invalid}}, nil
	}
	catalog := l.searchCatalog()
	var result searchResult
	switch input.mode {
	case searchModeDetails:
		result = catalog.details(input.names)
	case searchModeAll:
		result = catalog.allCapabilities(input.connectors)
	default:
		result = catalog.bestMatch(input.query, input.connectors)
	}
	result.mode = input.mode
	return ToolOutcome{Content: TextContent(result.String())},
		&searchSummary{mode: input.mode, toolCount: result.relevant}
}

// searchInput are the valid arguments of a search, with the mode they resolve to.
type searchInput struct {
	mode       string
	query      string
	names      []string // the exact function names asked for, as written
	connectors []string // the connectors named, as written
}

// parseSearchArguments checks the arguments against search_tool_functions' input schema and returns the first
// error as jsonschema-rs words it (the harness core's validator), in the order the model wrote the arguments.
func parseSearchArguments(arguments json.RawMessage) (searchInput, string) {
	input := searchInput{mode: searchModeBestMatch}
	root, err := parseJSONNode(arguments)
	if err != nil {
		return input, "tool arguments are not valid JSON"
	}
	if root.kind != jsonObject {
		return input, root.compact() + ` is not of type "object"`
	}
	mode := ""
	var functions, functionNames []string
	for i, key := range root.keys {
		value := root.values[i]
		var problem string
		switch key {
		case "mode":
			problem = checkString(key, value)
			if problem == "" && value.text != searchModeBestMatch && value.text != searchModeDetails &&
				value.text != searchModeAll {
				problem = fmt.Sprintf(`at /mode: %s is not one of "best_match", "details" or `+
					`"all_connector_capabilities"`, value.compact())
			}
			mode = value.text
		case "query":
			problem = checkString(key, value)
			input.query = value.text
		case "functions":
			functions, problem = checkNames(key, value)
		case "functionNames":
			functionNames, problem = checkNames(key, value)
		case "connectors":
			input.connectors, problem = checkNames(key, value)
		default:
			problem = unexpectedSearchArgument(key)
		}
		if problem != "" {
			return input, problem
		}
	}
	for _, name := range append(functions, functionNames...) {
		if strings.TrimSpace(name) != "" {
			input.names = append(input.names, name)
		}
	}
	switch {
	case len(input.names) > 0:
		// Exact names ask for their details whatever the mode says.
		input.mode = searchModeDetails
	case mode != "":
		input.mode = mode
	}
	return input, ""
}

func checkString(key string, value *jsonNode) string {
	if value.kind != jsonString {
		return fmt.Sprintf(`at /%s: %s is not of type "string"`, key, value.compact())
	}
	return ""
}

// checkNames checks a list of at most 10 non-empty strings.
func checkNames(key string, value *jsonNode) ([]string, string) {
	if value.kind != jsonArray {
		return nil, fmt.Sprintf(`at /%s: %s is not of type "array"`, key, value.compact())
	}
	if len(value.values) > 10 {
		return nil, fmt.Sprintf(`at /%s: %s has more than 10 items`, key, value.compact())
	}
	names := make([]string, 0, len(value.values))
	for i, item := range value.values {
		if item.kind != jsonString {
			return nil, fmt.Sprintf(`at /%s/%d: %s is not of type "string"`, key, i, item.compact())
		}
		if item.text == "" {
			return nil, fmt.Sprintf(`at /%s/%d: "" is shorter than 1 character`, key, i)
		}
		names = append(names, item.text)
	}
	return names, ""
}

// unexpectedSearchArgument is the error of an argument the schema does not have; a mode written as an argument
// name gets a hint with the call it meant.
func unexpectedSearchArgument(key string) string {
	message := fmt.Sprintf("Additional properties are not allowed (%s was unexpected). Allowed fields: %s.",
		"'"+key+"'", strings.Join(searchFields, ", "))
	hints := map[string]string{
		searchModeBestMatch: `"query": "<keywords>"`,
		searchModeDetails:   `"functions": ["<connector>.<function>"]`,
		searchModeAll:       `"connectors": ["<connector>"]`,
	}
	if hint, ok := hints[key]; ok {
		message += fmt.Sprintf(` "best_match", "details" and "all_connector_capabilities" are values of "mode", `+
			`not argument names. Call search_tool_functions with {"mode": "%s", %s}.`, key, hint)
	}
	return message
}

// searchResult is the answer of a search: its front matter's counts and its body.
type searchResult struct {
	mode                      string
	relevant, related, groups int
	notices                   int
	requested, loaded         int
	loadedFunctions           []*searchFunction
	details                   bool
	body                      string
}

// String is the answer the model reads: the front matter, a blank line, then the body.
func (r searchResult) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "---\nmode: %s\nrelevantFunctionCount: %d\nrelatedFunctionCount: %d\nrelatedConnectorCount: %d\n"+
		"relevantConnectorNoticeCount: %d\n", r.mode, r.relevant, r.related, r.groups, r.notices)
	if r.details {
		fmt.Fprintf(&b, "requestedFunctionCount: %d\nloadedFunctionCount: %d\n", r.requested, r.loaded)
		if len(r.loadedFunctions) > 0 {
			b.WriteString("loadedFunctions:\n")
			for _, function := range r.loadedFunctions {
				fmt.Fprintf(&b, "  - name: %s\n    connector: %s\n", function.fullName(), function.group)
			}
		}
	}
	b.WriteString("---\n\n" + r.body)
	return b.String()
}

// connectorFilter splits the connectors a call names into the ones it wrote (blank ones left out) and the groups
// of the catalog they name exactly, once each.
func (c *searchCatalog) connectorFilter(connectors []string) (named []string, groups []string) {
	for _, connector := range connectors {
		trimmed := strings.TrimSpace(connector)
		if trimmed == "" {
			continue
		}
		named = append(named, connector)
		if !slices.Contains(groups, trimmed) && slices.ContainsFunc(c.functions, func(f *searchFunction) bool {
			return f.group == trimmed
		}) {
			groups = append(groups, trimmed)
		}
	}
	return named, groups
}

func noExactConnectors(named []string) searchResult {
	return searchResult{body: "No exact connectors found for: " + strings.Join(named, ", ") +
		". Try a connector name returned by best_match mode."}
}

// maxDiscoveredFunctions bounds the names best_match returns.
const maxDiscoveredFunctions = 20

// bestMatch ranks the catalog's functions for query, within the named connectors when there are some.
func (c *searchCatalog) bestMatch(query string, connectors []string) searchResult {
	query = strings.TrimSpace(query)
	if query == "" {
		return searchResult{body: "No query provided. Describe the capability you need for best_match mode."}
	}
	named, groups := c.connectorFilter(connectors)
	corpus := c.functions
	if len(named) > 0 {
		if len(groups) == 0 {
			return noExactConnectors(named)
		}
		corpus = slices.DeleteFunc(slices.Clone(corpus), func(f *searchFunction) bool {
			return !slices.Contains(groups, f.group)
		})
	}
	hits := c.rank(corpus, query)
	if len(hits) == 0 {
		if len(named) > 0 {
			return searchResult{body: fmt.Sprintf("No matching tool functions found for query %q in connectors: %s. "+
				"Search again without the connector filter, or continue without a tool function.", query,
				strings.Join(named, ", "))}
		}
		return searchResult{body: fmt.Sprintf("No matching tool functions found for query %q. If no other "+
			"connector applies, continue without a tool function.", query)}
	}
	result := searchResult{related: len(hits)}
	var b strings.Builder
	b.WriteString("# Best Matching Tool Candidates\n\n")
	if len(hits) > maxDiscoveredFunctions {
		b.WriteString("moreCandidatesAvailable: true\n\n")
		hits = hits[:maxDiscoveredFunctions]
	}
	var shownGroups []string
	for i, hit := range hits {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%d. %s - %s", i+1, hit.function.fullName(), strconv.FormatFloat(hit.score, 'f', 1, 64))
		if !slices.Contains(shownGroups, hit.function.group) {
			shownGroups = append(shownGroups, hit.function.group)
		}
	}
	result.relevant, result.groups = len(hits), len(shownGroups)
	var guidance []string
	for _, group := range shownGroups {
		if text, ok := c.guidance[group]; ok {
			guidance = append(guidance, fmt.Sprintf("  <connector>\n    <name>%s</name>\n    <status>connected</status>\n"+
				"    <guidance>%s</guidance>\n  </connector>\n", group, text))
		}
	}
	if len(guidance) > 0 {
		b.WriteString("\n\n# Connector Guidance\n\n<connector-guidance>\n" + strings.Join(guidance, "") +
			"</connector-guidance>")
		result.notices = len(guidance)
	}
	result.body = b.String()
	return result
}

// allCapabilities lists every function of the named connectors.
func (c *searchCatalog) allCapabilities(connectors []string) searchResult {
	named, groups := c.connectorFilter(connectors)
	if len(named) == 0 {
		return searchResult{body: "All_connector_capabilities mode requires at least one exact connector name."}
	}
	if len(groups) == 0 {
		return noExactConnectors(named)
	}
	var names []string
	for _, function := range c.functions {
		if slices.Contains(groups, function.group) {
			names = append(names, function.fullName())
		}
	}
	if len(names) == 0 {
		return searchResult{groups: len(groups),
			body: "No callable tool functions are currently exposed for the requested connectors."}
	}
	slices.Sort(names)
	var b strings.Builder
	b.WriteString("# All Connector Capabilities\n\n")
	for i, name := range names {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%d. %s", i+1, name)
	}
	return searchResult{relevant: len(names), related: len(names), groups: len(groups), body: b.String()}
}

// lookup resolves an exact function name: "group.function", "tools.group.function", or a bare function name,
// which is the first function of the catalog with that name.
func (c *searchCatalog) lookup(name string) *searchFunction {
	name = strings.TrimSpace(name)
	find := func(match func(*searchFunction) bool) *searchFunction {
		if i := slices.IndexFunc(c.functions, match); i >= 0 {
			return c.functions[i]
		}
		return nil
	}
	if rest, ok := strings.CutPrefix(name, "tools."); ok {
		return find(func(f *searchFunction) bool { return f.fullName() == rest })
	}
	if function := find(func(f *searchFunction) bool { return f.fullName() == name }); function != nil {
		return function
	}
	if strings.Contains(name, ".") {
		return nil
	}
	return find(func(f *searchFunction) bool { return f.name == name })
}

// details gives the declarations of the named functions, and names the ones it did not find.
func (c *searchCatalog) details(names []string) searchResult {
	result := searchResult{details: true, requested: len(names)}
	var missing []string
	for _, name := range names {
		function := c.lookup(name)
		switch {
		case function == nil:
			missing = append(missing, "- No exact tool function found for: "+name)
		case !slices.Contains(result.loadedFunctions, function):
			result.loadedFunctions = append(result.loadedFunctions, function)
		}
	}
	if len(names) == 0 {
		missing = []string{"- Details mode requires at least one exact function name returned by best_match or " +
			"all_connector_capabilities mode."}
	}
	var groups []string
	var blocks []string
	for i, function := range result.loadedFunctions {
		if !slices.Contains(groups, function.group) {
			groups = append(groups, function.group)
		}
		blocks = append(blocks, fmt.Sprintf("```ts\n// Result %d.\n// connector: %s\n// function: %s\n// tool: tools.%s\n\n%s```",
			i+1, function.group, function.fullName(), function.fullName(), function.declaration()))
	}
	result.loaded = len(result.loadedFunctions)
	result.relevant, result.related, result.groups = result.loaded, result.loaded, len(groups)
	body := "# Tool Function Details\n\n"
	if len(blocks) == 0 {
		body += "No exact tool function details loaded. Call best_match/all_connector_capabilities first, then " +
			"request exact returned function names."
	} else {
		body += strings.Join(blocks, "\n\n")
	}
	if len(missing) > 0 {
		body += "\n\n# Missing Exact Names\n\n" + strings.Join(missing, "\n")
	}
	result.body = body
	return result
}

// searchHit is a function best_match found, with its score.
type searchHit struct {
	function *searchFunction
	score    float64
}

// searchDocument is the indexed text of one function: its term frequencies, each term's weight, and its length.
type searchDocument struct {
	frequency map[string]int
	weight    map[string]float64
	length    int
}

// document indexes a function as the harness core does: its connector and name repeated, "tools" and its
// description, with weight 2; its TypeScript declaration and its connector's guidance with weight 1. A term's
// weight is the highest of the parts it appears in.
func (c *searchCatalog) document(function *searchFunction) searchDocument {
	doc := searchDocument{frequency: map[string]int{}, weight: map[string]float64{}}
	add := func(text string, weight float64) {
		for _, term := range searchTerms(text) {
			doc.frequency[term]++
			doc.weight[term] = max(doc.weight[term], weight)
			doc.length++
		}
	}
	g, f := function.group, function.name
	add(strings.Join([]string{g, g, g, f, f, f, f, "tools", function.description}, " "), 2)
	add(function.declaration(), 1)
	if guidance, ok := c.guidance[g]; ok {
		add(guidance, 1)
	}
	return doc
}

// rank scores the corpus for query with BM25 (k1 1.2, b 0.75) and returns the functions that match, best first,
// then by name.
func (c *searchCatalog) rank(corpus []*searchFunction, query string) []searchHit {
	if len(corpus) == 0 {
		return nil
	}
	documents := make([]searchDocument, len(corpus))
	total := 0
	for i, function := range corpus {
		documents[i] = c.document(function)
		total += documents[i].length
	}
	averageLength := float64(total) / float64(len(corpus))
	var terms []string
	for _, term := range searchTerms(query) {
		if !slices.Contains(terms, term) {
			terms = append(terms, term)
		}
	}
	n := float64(len(corpus))
	var hits []searchHit
	for i, doc := range documents {
		score := 0.0
		for _, term := range terms {
			frequency := float64(doc.frequency[term])
			if frequency == 0 {
				continue
			}
			containing := 0.0
			for _, other := range documents {
				if other.frequency[term] > 0 {
					containing++
				}
			}
			idf := math.Log(1 + (n-containing+0.5)/(containing+0.5))
			norm := 1.2 * (0.25 + 0.75*float64(doc.length)/averageLength)
			score += idf * doc.weight[term] * frequency * 2.2 / (frequency + norm)
		}
		if score > 0 {
			hits = append(hits, searchHit{function: corpus[i], score: score})
		}
	}
	slices.SortStableFunc(hits, func(a, b searchHit) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		}
		return strings.Compare(a.function.fullName(), b.function.fullName())
	})
	return hits
}

// searchTerms splits text into lowercase terms: runs of ASCII letters and digits, also split where camelCase
// changes word (getHTTPResponse: get, http, response). Digits stay with their word.
func searchTerms(text string) []string {
	var terms []string
	isWord := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
	}
	isUpper := func(c byte) bool { return c >= 'A' && c <= 'Z' }
	isLower := func(c byte) bool { return c >= 'a' && c <= 'z' }
	isDigit := func(c byte) bool { return c >= '0' && c <= '9' }
	for i := 0; i < len(text); {
		if !isWord(text[i]) {
			i++
			continue
		}
		end := i
		for end < len(text) && isWord(text[end]) {
			end++
		}
		run := text[i:end]
		start := 0
		for j := 1; j < len(run); j++ {
			previous, current := run[j-1], run[j]
			next := byte(0)
			if j+1 < len(run) {
				next = run[j+1]
			}
			if isUpper(current) && (isLower(previous) || isDigit(previous) || (isUpper(previous) && isLower(next))) {
				terms = append(terms, strings.ToLower(run[start:j]))
				start = j
			}
		}
		terms = append(terms, strings.ToLower(run[start:]))
		i = end
	}
	return terms
}
