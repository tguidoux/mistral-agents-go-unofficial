package tests

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
)

// mcpWeatherServer serves an MCP server over streamable HTTP with the tools the Python oracle was recorded against.
func mcpWeatherServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"},
		&mcp.ServerOptions{Instructions: "Weather tools for cities."})
	server.AddTool(&mcp.Tool{Name: "get_weather", Description: "Get the weather of a city.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string","description":"The city"}},"required":["city"]}`)},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			auth := req.Extra.Header.Get("Authorization")
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{
				Text: "sunny in " + string(req.Params.Arguments) + " auth=" + auth}}}, nil
		})
	server.AddTool(&mcp.Tool{Name: "Search-Docs", Description: "Search the docs.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`)},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "doc"}},
				StructuredContent: map[string]any{"hits": 1}}, nil
		})
	server.AddTool(&mcp.Tool{Name: "danger", Description: "Dangerous.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "boom"}}}, nil
		})
	httpServer := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(httpServer.Close)
	return httpServer
}

func remoteMCP(t *testing.T, url string, options agents.RemoteMCPOptions) *agents.RemoteMCP {
	t.Helper()
	source, err := agents.NewRemoteMCP(url, options)
	require.NoError(t, err)
	return source
}

func TestRemoteMCPToolsRunDirectlyAndInPrograms(t *testing.T) {
	t.Setenv("MCP_TOK", "Bearer t1")
	server := mcpWeatherServer(t)
	source := remoteMCP(t, server.URL+"/mcp", agents.RemoteMCPOptions{ModelAccess: agents.ToolAccessBoth,
		AuthHeaderEnvVars: map[string]string{"Authorization": "MCP_TOK"}, DisabledTools: []string{"danger"}})
	agent, model := scripted(t, newAgent(t, agents.WithMCPs(map[string]*agents.RemoteMCP{"Weather Srv": source})),
		script.Call("weather_srv_get_weather", map[string]any{"city": "Paris"}),
		script.RunTypescript("async function main(){ return [await tools.Weather_Srv.get_weather({city:\"Lyon\"}), "+
			"await tools.Weather_Srv.Search_Docs({q:\"x\"})] }"),
		script.Reply("done"))
	state, err := agent.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	assert.Equal(t, "done", text(completed(t, state)))
	require.NoError(t, model.AssertConsumed())
	// The direct names are "<normalized server name>_<tool>", as Python offers them; disabled tools are left out.
	tools := model.ToolNames(0)
	assert.Contains(t, tools, "weather_srv_get_weather")
	assert.Contains(t, tools, "weather_srv_Search_Docs")
	assert.NotContains(t, tools, "weather_srv_danger")
	transcript := model.Transcript(2)
	assert.Contains(t, strings.Join(transcript, "\n"), `sunny in {"city":"Paris"} auth=Bearer t1`)
	assert.Contains(t, transcript[len(transcript)-1], `sunny in {\"city\":\"Lyon\"} auth=Bearer t1`)
	assert.Contains(t, transcript[len(transcript)-1], `{"hits":1}`)
}

func TestRemoteMCPProgrammaticByDefault(t *testing.T) {
	server := mcpWeatherServer(t)
	source := remoteMCP(t, server.URL+"/mcp", agents.RemoteMCPOptions{})
	agent, model := scripted(t, newAgent(t, agents.WithMCPs(map[string]*agents.RemoteMCP{"Weather Srv": source})),
		script.RunTypescript("async function main(){ return await tools.Weather_Srv.get_weather({city:\"Rome\"}) }"),
		script.Reply("done"))
	_, err := agent.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	require.NoError(t, model.AssertConsumed())
	for _, name := range model.ToolNames(0) {
		assert.NotContains(t, name, "weather_srv")
	}
	transcript := model.Transcript(1)
	assert.Contains(t, transcript[len(transcript)-1], `sunny in {\"city\":\"Rome\"}`)
}

func TestRemoteMCPUnreachableGivesNoticeAndContext(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL + "/mcp"
	server.Close()
	source := remoteMCP(t, url, agents.RemoteMCPOptions{ModelAccess: agents.ToolAccessBoth})
	agent, model := scripted(t, newAgent(t, agents.WithMCPs(map[string]*agents.RemoteMCP{"Weather Srv": source})),
		script.Reply("a"), script.Reply("b"))
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	_, _, err = session.Run(ctx, agents.UserText("one"))
	require.NoError(t, err)
	_, _, err = session.Run(ctx, agents.UserText("two"))
	require.NoError(t, err)
	first := model.Transcript(0)
	// The context comes before the user's text, as Python's blocks "<Context>\n", the text, "\n</Context>" joined by "\n".
	assert.Equal(t, "user: <Context>\n\nWeather Srv tools are unavailable because the server could not be reached "+
		"(MCP request failed: ConnectError). You cannot call them; they are checked again when the user sends their "+
		"next message. Do not guess what they would return: tell the user that you cannot reach Weather Srv right "+
		"now.\n\n</Context>\none", first[len(first)-1])
	// The notice is shown once while it stands: the second turn reads no new context.
	second := model.Transcript(1)
	assert.Equal(t, "user: two", second[len(second)-1])
}

func TestStrictSourcesCancelsTheSession(t *testing.T) {
	t.Setenv("AGENTS_SDK_STRICT_SOURCES", "1")
	t.Setenv("MCP_MISSING", "")
	server := mcpWeatherServer(t)
	source := remoteMCP(t, server.URL+"/mcp", agents.RemoteMCPOptions{
		AuthHeaderEnvVars: map[string]string{"Authorization": "MCP_MISSING"}})
	agent, _ := scripted(t, newAgent(t, agents.WithMCPs(map[string]*agents.RemoteMCP{"Weather Srv": source})),
		script.Reply("never"))
	_, err := agent.StartSession(ctx)
	var leftOut *agents.SourcesLeftOutError
	require.ErrorAs(t, err, &leftOut)
	assert.Contains(t, err.Error(), "AGENTS_SDK_STRICT_SOURCES is on, and Session ")
	assert.Contains(t, err.Error(), "started without these sources:\n- Weather Srv tools are unavailable because its "+
		"credential is not available (MCP source 'Weather Srv': environment variable MCP_MISSING is unset or empty "+
		"here).\nFix them, or turn AGENTS_SDK_STRICT_SOURCES off to start without them.")
}

// connectorsAPI is a fake of the Mistral connectors API: gmail is signed in, notion is not until signedIn is set.
type connectorsAPI struct {
	mu       sync.Mutex
	signedIn bool
	calls    []string
}

func (f *connectorsAPI) handler(t *testing.T) http.Handler {
	reply := func(w http.ResponseWriter, status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
	tools := map[string]string{
		"c-gmail":  `[{"name":"send_email","description":"Send an email.","inputSchema":{"type":"object","properties":{"to":{"type":"string"}},"required":["to"]}}]`,
		"c-notion": `[{"name":"search-pages","description":"Search pages.","inputSchema":{"type":"object","properties":{"q":{"type":"string"}}}}]`,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		signedIn := f.signedIn
		f.mu.Unlock()
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/connectors/"), "/")
		switch {
		case parts[0] == "bootstrap":
			notion := `{"id":"c-notion","name":"notion","status":{"is_ready":false},"auth_action":{"type":"oauth"},"tools":[]}`
			if signedIn {
				notion = `{"id":"c-notion","name":"notion","status":{"is_ready":true},"tools":` + tools["c-notion"] + `}`
			}
			reply(w, 200, `{"connectors":[{"id":"c-gmail","name":"gmail","status":{"is_ready":true},"tools":`+
				tools["c-gmail"]+`},`+notion+`]}`)
		case len(parts) == 1 && (parts[0] == "gmail" || parts[0] == "notion"):
			reply(w, 200, `{"id":"c-`+parts[0]+`","name":"`+parts[0]+`"}`)
		case len(parts) == 1:
			reply(w, 404, `{"detail":"not found"}`)
		case len(parts) == 2 && parts[1] == "tools":
			if parts[0] == "c-notion" && !signedIn {
				reply(w, 401, `{"detail":"Authentication required"}`)
				return
			}
			reply(w, 200, tools[parts[0]])
		case len(parts) == 4 && parts[3] == "call":
			var body struct {
				Arguments json.RawMessage `json:"arguments"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			text, _ := json.Marshal("called " + parts[2] + " " + string(body.Arguments))
			reply(w, 200, `{"content":[{"type":"text","text":`+string(text)+`}]}`)
		default:
			t.Errorf("unexpected connectors request %s %s", r.Method, r.URL.Path)
			reply(w, 400, `{"detail":"?"}`)
		}
	})
}

func fakeConnectors(t *testing.T) *connectorsAPI {
	t.Helper()
	// The fake serves only the connectors API: no session telemetry.
	t.Setenv("AGENTS_SDK_TELEMETRY_ENABLED", "0")
	fake := &connectorsAPI{}
	server := httptest.NewServer(fake.handler(t))
	t.Cleanup(server.Close)
	t.Setenv("MISTRAL_API_URL", server.URL)
	t.Setenv("MISTRAL_API_KEY", "fake")
	return fake
}

func connector(t *testing.T, name string, opts ...agents.ConnectorOption) *agents.Connector {
	t.Helper()
	c, err := agents.NewConnector(name, opts...)
	require.NoError(t, err)
	return c
}

func TestConnectorSignInMountsItsTools(t *testing.T) {
	fake := fakeConnectors(t)
	agent, model := scripted(t, newAgent(t, agents.WithConnectors(connector(t, "gmail"), connector(t, "notion"))),
		script.RunTypescript(`async function main(){ return await tools.connector_gmail.send_email({to:"a@b.c"}) }`),
		script.Call("request_sign_in", map[string]any{"sources": []any{map[string]any{"type": "connector", "id": "notion"}}}),
		script.RunTypescript(`async function main(){ return await tools.connector_notion.search_pages({q:"x"}) }`),
		script.Reply("done"))
	var asked []agents.SignInRequest
	state, err := agent.Run(ctx, agents.UserText("hi"), agents.OnSignIn(
		func(_ context.Context, signIn agents.OpenSignIn) (agents.SignInResponse, error) {
			asked = append(asked, signIn.Requests...)
			fake.mu.Lock()
			fake.signedIn = true
			fake.mu.Unlock()
			return agents.SignInAnswer{Connected: []string{"notion"}}, nil
		}))
	require.NoError(t, err)
	assert.Equal(t, "done", text(completed(t, state)))
	require.NoError(t, model.AssertConsumed())
	require.Len(t, asked, 1)
	assert.Equal(t, "notion", asked[0].ID)
	assert.Equal(t, "notion", asked[0].Name)
	assert.Contains(t, model.ToolNames(0), "request_sign_in")
	first := model.Transcript(0)
	assert.Equal(t, "user: <Context>\n\nConnector 'notion' is not signed in. Call request_sign_in with "+
		`{"sources": [{"type": "connector", "id": "notion"}]} to ask the user to sign in.`+"\n\n</Context>\nhi",
		first[len(first)-1])
	afterGmail := model.Transcript(1)
	assert.Contains(t, afterGmail[len(afterGmail)-1], `called send_email {\"to\":\"a@b.c\"}`)
	afterSignIn := model.Transcript(2)
	assert.Equal(t, "tool: Connected notion (notion): their tools are now available.", afterSignIn[len(afterSignIn)-1])
	last := model.Transcript(3)
	assert.Contains(t, last[len(last)-1], `called search-pages {\"q\":\"x\"}`)
}

func TestConnectorSignInDenied(t *testing.T) {
	fakeConnectors(t)
	agent, model := scripted(t, newAgent(t, agents.WithConnectors(connector(t, "notion"))),
		script.Call("request_sign_in", map[string]any{"sources": []any{map[string]any{"type": "connector", "id": "notion"}}}),
		script.Call("request_sign_in", map[string]any{"sources": []any{map[string]any{"type": "connector", "id": "nope"}}}),
		script.Reply("done"))
	_, err := agent.Run(ctx, agents.UserText("hi"), agents.OnSignIn(
		func(context.Context, agents.OpenSignIn) (agents.SignInResponse, error) {
			return agents.SignInAnswer{Denied: []string{"notion"}}, nil
		}))
	require.NoError(t, err)
	denied := model.Transcript(1)
	assert.Equal(t, "tool: The user denied notion (notion). Do not request a sign-in to notion (notion) again or look "+
		"for other credentials for them in this turn. Tell the user what is still blocked, and continue with work "+
		"that does not need it, including public access that works. If an attempt without this sign-in fails on the "+
		"same protected resource, do not keep trying other routes to it.", denied[len(denied)-1])
	unknown := model.Transcript(2)
	assert.Contains(t, unknown[len(unknown)-1], "No source the user can sign in to has the id nope. Pass the type "+
		"and id that a notice gives.")
}

func TestAllConnectorsListsUnauthenticatedSources(t *testing.T) {
	fakeConnectors(t)
	all, err := agents.NewAllConnectors()
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithConnectors(all)),
		script.Call("list_unauthenticated_sources", map[string]any{}), script.Reply("done"))
	_, err = agent.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	assert.Equal(t, []string{"list_unauthenticated_sources", "request_sign_in"}, model.ToolNames(0)[2:])
	transcript := model.Transcript(1)
	// A discovered connector that is not signed in gets no notice: the model lists it.
	assert.Equal(t, "user: hi", transcript[1])
	assert.Equal(t, `tool: {"sources":[{"type":"connector","id":"notion","name":"notion"}]}`, transcript[len(transcript)-1])
}

func TestConnectorWithoutAutoAuthOffersNoSignIn(t *testing.T) {
	fakeConnectors(t)
	agent, model := scripted(t, newAgent(t, agents.WithConnectors(connector(t, "notion", agents.ConnectorAutoAuth(false)))),
		script.Reply("done"))
	_, err := agent.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	assert.NotContains(t, model.ToolNames(0), "request_sign_in")
	transcript := model.Transcript(0)
	assert.Equal(t, "user: <Context>\n\nConnector 'notion' is not signed in, so its tools cannot be used in this "+
		"session.\n\n</Context>\nhi", transcript[len(transcript)-1])
}

func writeSkill(t *testing.T, dir, markdown string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "scripts"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(markdown), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", "merge.sh"), []byte("echo merge\n"), 0o755))
	return dir
}

func TestLocalSkillIsServedAsSandboxFiles(t *testing.T) {
	t.Setenv("ALLOW_DANGEROUS_LOCAL_HOST", "1")
	t.Setenv("AGENTS_SDK_EXPERIMENTAL_WARNINGS", "0")
	dir := writeSkill(t, filepath.Join(t.TempDir(), "pdf-tools"), "---\nname: pdf-tools\ndescription: Work with PDF "+
		"files, extract text and merge.\n---\n# PDF tools\n\nUse `scripts/merge.sh` to merge.\n")
	bundle, err := agents.LocalSkillBundleFromDirectory(dir)
	require.NoError(t, err)
	keep := false
	sandbox, err := agents.NewDangerousLocalSandbox(agents.DangerousLocalSandboxOptions{Workspace: t.TempDir(),
		DeleteOnCleanup: &keep})
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithSkills(bundle), agents.WithEnvironment(sandbox)),
		script.Call("skill", map[string]any{"name": "pdf-tools"}),
		script.Call("skill", map[string]any{"name": "pdf-tool"}),
		script.Reply("done"))
	_, err = agent.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	require.NoError(t, model.AssertConsumed())
	assert.Equal(t, "skill", model.ToolNames(0)[len(model.ToolNames(0))-1])
	system := model.Transcript(0)[0]
	assert.True(t, strings.HasPrefix(system, "system: Find relevant skills with the `skill` tool"), system)
	assert.Contains(t, system, "## Available Skills\n\nSkills contain task-specific instructions.")
	assert.Contains(t, system, "<available-skills>\n  <skill>\n    <name>pdf-tools</name>\n    <description>Work with "+
		"PDF files, extract text and merge.</description>\n  </skill>\n</available-skills>")
	loaded := model.Transcript(1)
	result := loaded[len(loaded)-1]
	// The folder is content-addressed like Python's: the same bundle gets the same folder name.
	assert.Contains(t, result, "/pdf-tools-f37b0e77a064/SKILL.md\n\n---\nname: pdf-tools\n")
	assert.True(t, strings.HasPrefix(result, "tool: Skill path: "), result)
	unknown := model.Transcript(2)
	assert.Equal(t, `tool: Skill "pdf-tool" is not available. Did you mean: "pdf-tools"? Use an exact name from the `+
		`available skills below. Connector names and unlisted names in skill instructions are not skills. Available `+
		`skills: "pdf-tools".`, unknown[len(unknown)-1])
}

func TestSkillChecks(t *testing.T) {
	dir := writeSkill(t, filepath.Join(t.TempDir(), "bad"), "---\nname: bad\n---\n\nBody\n")
	bad, err := agents.LocalSkillBundleFromDirectory(dir)
	require.NoError(t, err)
	// Without a sandbox that holds files, skills are refused before anything runs.
	agent, _ := scripted(t, newAgent(t, agents.WithSkills(bad)), script.Reply("never"))
	_, err = agent.Run(ctx, agents.UserText("hi"))
	var unsupported *agents.UnsupportedAgentFeatureError
	require.ErrorAs(t, err, &unsupported)
	assert.Equal(t, "Unsupported Agents SDK feature 'skills': skills are served as sandbox files and NoSandbox() "+
		"cannot hold files; use a sandbox that holds files, such as environment=MistralSandbox()", err.Error())

	// A SKILL.md without a description fails the start, as Python's SkillProvisioningError.
	sandbox, err := agents.NewDangerousLocalSandbox(agents.DangerousLocalSandboxOptions{Workspace: t.TempDir()})
	require.NoError(t, err)
	agent, _ = scripted(t, newAgent(t, agents.WithSkills(bad), agents.WithEnvironment(sandbox)), script.Reply("never"))
	_, err = agent.Run(ctx, agents.UserText("hi"))
	var provisioning *agents.SkillProvisioningError
	require.True(t, errors.As(err, &provisioning), "%T: %v", err, err)
	assert.Equal(t, "SkillProvisioningError: a local skill bundle is not valid: Invalid skill metadata for 'bad'",
		err.Error())

	// A Registry skill is served at one exact version.
	unpinned := &agents.RegistrySkill{ID: "0b8a6a8e-8a43-4f39-9a5e-0d2a5c1b7f10"}
	agent, _ = scripted(t, newAgent(t, agents.WithSkills(unpinned), agents.WithEnvironment(sandbox)), script.Reply("never"))
	_, err = agent.Run(ctx, agents.UserText("hi"))
	require.ErrorAs(t, err, &unsupported)
	assert.Contains(t, err.Error(), "registry skill 0b8a6a8e-8a43-4f39-9a5e-0d2a5c1b7f10 has no version; sandbox files "+
		"serve one exact version, so set RegistrySkill(version=...)")
}
