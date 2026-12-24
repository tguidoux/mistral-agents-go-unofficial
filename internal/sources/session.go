package sources

import (
	"context"
	"log/slog"
	"sync"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// Config are the capability sources of one agent configuration.
type Config struct {
	// MCPs are the agent's MCP servers, ordered by key.
	MCPs       []*MCPServer
	Connectors *Connectors
	Skills     *Skills
	// Programmatic says whether programmatic tool calling is on: off, every MCP tool is a direct call.
	Programmatic bool
}

// Set is the harness.Sources of one agent configuration: what each of its sessions reaches (Python the capability
// manager's materializations).
type Set struct {
	config Config

	mu       sync.Mutex
	sessions map[string]*sessionState
	// started is the preparation Start ran before the session existed, for the first session to prepare.
	started       *sessionState
	startedUpdate harness.SourcesUpdate
}

// sessionState is what one session reaches of its sources.
type sessionState struct {
	// prepare serializes the session's preparations.
	prepare sync.Mutex

	mu         sync.Mutex
	prepared   bool
	mcpTools   map[string][]*harness.ToolSpec
	mcpNotices map[string][]Notice
	mcpFailed  map[string]bool
	mcpListed  map[string]bool
	// connectors are the session's connectors; connectorsFailed says the connector listing failed.
	connectors       []*connector
	connectorsFailed bool
	notices          noticeState
	// refusals are the connectors the user denied, by turn.
	refusals map[string]map[string]bool
	skills   []skillEntry
}

// New returns the sources of config.
func New(config Config) *Set {
	return &Set{config: config, sessions: map[string]*sessionState{}}
}

var _ harness.Sources = (*Set)(nil)

func newSessionState() *sessionState {
	return &sessionState{mcpTools: map[string][]*harness.ToolSpec{}, mcpNotices: map[string][]Notice{},
		mcpFailed: map[string]bool{}, mcpListed: map[string]bool{}, refusals: map[string]map[string]bool{}}
}

// state returns the session's state, created when missing.
func (s *Set) state(sessionID string) *sessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.sessions[sessionID]
	if !ok {
		state = newSessionState()
		s.sessions[sessionID] = state
	}
	return state
}

// Start prepares the sources before the session that uses them starts (Python the start's materialization), so a
// strict start can read its notices; the first session to prepare takes it.
func (s *Set) Start(ctx context.Context) (harness.SourcesUpdate, error) {
	state := newSessionState()
	update, err := s.refresh(ctx, "", state)
	if err != nil {
		return harness.SourcesUpdate{}, err
	}
	update.AtStart = true
	s.mu.Lock()
	s.started, s.startedUpdate = state, update
	s.mu.Unlock()
	return update, nil
}

// Prepare lists again what needs it at the start of a turn and returns what changed.
func (s *Set) Prepare(ctx context.Context, sessionID string) (harness.SourcesUpdate, error) {
	s.mu.Lock()
	if _, ok := s.sessions[sessionID]; !ok && s.started != nil {
		s.sessions[sessionID] = s.started
		update := s.startedUpdate
		s.started = nil
		s.mu.Unlock()
		return update, nil
	}
	s.mu.Unlock()
	state := s.state(sessionID)
	state.prepare.Lock()
	defer state.prepare.Unlock()
	state.mu.Lock()
	atStart := !state.prepared
	state.mu.Unlock()
	update, err := s.refresh(ctx, sessionID, state)
	update.AtStart = atStart
	return update, err
}

// refresh lists the sources that need it: every source the first time, then the MCP servers whose listing failed
// and the connectors that were unavailable (Python the turn start's refresh of failed sources).
func (s *Set) refresh(ctx context.Context, sessionID string, state *sessionState) (harness.SourcesUpdate, error) {
	state.mu.Lock()
	first := !state.prepared
	var servers []*MCPServer
	for _, server := range s.config.MCPs {
		if first || state.mcpFailed[server.Key] {
			servers = append(servers, server)
		}
	}
	relistConnectors := s.config.Connectors != nil && (first || state.connectorsFailed ||
		hasUnavailable(state.connectors))
	state.mu.Unlock()

	var wg sync.WaitGroup
	type listed struct {
		catalog mcpCatalog
		err     error
	}
	results := make([]listed, len(servers))
	for i, server := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			catalog, err := server.listTools(ctx)
			results[i] = listed{catalog, err}
		}()
	}
	var connectors []*connector
	var connectorsErr error
	if relistConnectors {
		connectors, connectorsErr = s.config.Connectors.describe(ctx)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return harness.SourcesUpdate{}, ctx.Err()
	}
	var skills []skillEntry
	if first && s.config.Skills != nil {
		catalog, err := s.config.Skills.provision(ctx, sessionID)
		if err != nil {
			if _, bad := err.(*ProvisioningError); bad {
				return harness.SourcesUpdate{}, err
			}
			slog.Warn("agents_sdk skills unavailable", "operation", "provision", "reason", err.Error())
		}
		skills = catalog
	}

	state.mu.Lock()
	defer state.mu.Unlock()
	state.prepared = true
	if first {
		state.skills = skills
	}
	for i, server := range servers {
		result := results[i]
		state.mcpListed[server.Key] = true
		if result.err != nil {
			state.mcpFailed[server.Key] = true
			state.mcpTools[server.Key] = nil
			state.mcpNotices[server.Key] = []Notice{server.listFailureNotice(result.err)}
			continue
		}
		state.mcpFailed[server.Key] = false
		specs, notice := server.toolSpecs(result.catalog, s.config.Programmatic)
		state.mcpTools[server.Key] = specs
		state.mcpNotices[server.Key] = nil
		if notice != nil {
			state.mcpNotices[server.Key] = []Notice{*notice}
		}
	}
	if relistConnectors {
		if connectorsErr != nil {
			slog.Warn("mistral_connectors_unavailable", "source_id", connectorsSourceID, "error", connectorsErr.Error())
			state.connectorsFailed = true
		} else {
			state.connectorsFailed = false
			state.connectors = connectors
		}
	}
	return s.notify(state), nil
}

// notify publishes the session's current notices and the context of what changed (Python
// replace_capability_notices and capability_context_to_deliver). The caller holds state.mu.
func (s *Set) notify(state *sessionState) harness.SourcesUpdate {
	var notices []Notice
	healthy := map[string]string{}
	var healthyOrder []string
	if c := s.config.Connectors; c != nil {
		if state.connectorsFailed {
			notices = append(notices, unavailableConnectorsCatalog())
		} else {
			notices = append(notices, c.notices(state.connectors)...)
			recovered := healthyConnectors(state.connectors)
			healthyOrder = append(healthyOrder, connectorsSourceID)
			for _, conn := range state.connectors {
				if id := connectorsSourceID + ":" + conn.id; recovered[id] != "" {
					healthyOrder = append(healthyOrder, id)
				}
			}
			for id, text := range recovered {
				healthy[id] = text
			}
		}
	}
	for _, server := range s.config.MCPs {
		notices = append(notices, state.mcpNotices[server.Key]...)
		if state.mcpListed[server.Key] && !state.mcpFailed[server.Key] {
			healthy[server.ID] = server.Name + " tools are available again."
			healthyOrder = append(healthyOrder, server.ID)
		}
	}
	published, contexts := state.notices.replace(notices, healthy, healthyOrder)
	if c := s.config.Connectors; c != nil && c.Discovery != nil && !state.connectorsFailed {
		contexts = combinedConnectorContext(contexts, healthy)
	}
	return harness.SourcesUpdate{Notices: published, Context: contexts}
}

// refreshConnectors lists the connectors again after a sign-in, so the connected ones' tools are mounted.
func (s *Set) refreshConnectors(ctx context.Context, state *sessionState) {
	connectors, err := s.config.Connectors.describe(ctx)
	if err != nil {
		return
	}
	state.mu.Lock()
	state.connectors = connectors
	state.connectorsFailed = false
	state.mu.Unlock()
}

func hasUnavailable(connectors []*connector) bool {
	for _, conn := range connectors {
		if conn.status == statusUnavailable {
			return true
		}
	}
	return false
}

// Tools are the session's MCP tools, by server key, then its connectors' tools.
func (s *Set) Tools(sessionID string) []*harness.ToolSpec {
	state := s.lookup(sessionID)
	if state == nil {
		return nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	var tools []*harness.ToolSpec
	for _, server := range s.config.MCPs {
		tools = append(tools, state.mcpTools[server.Key]...)
	}
	if c := s.config.Connectors; c != nil && !state.connectorsFailed {
		for _, conn := range state.connectors {
			if conn.status == statusAuthenticated {
				tools = append(tools, c.toolSpecs(conn)...)
			}
		}
	}
	return tools
}

// TrailingTools are the sign-in tools, then the skill tool.
func (s *Set) TrailingTools(sessionID string) []*harness.ToolSpec {
	state := s.lookup(sessionID)
	if state == nil {
		return nil
	}
	state.mu.Lock()
	tools := s.signInTools(state)
	hasSkills := len(state.skills) > 0
	state.mu.Unlock()
	if hasSkills {
		tools = append(tools, s.config.Skills.skillTool(func() []skillEntry {
			state.mu.Lock()
			defer state.mu.Unlock()
			return state.skills
		}))
	}
	return tools
}

// Prompt is the skills' part of the system prompt.
func (s *Set) Prompt(sessionID string) harness.SourcesPrompt {
	state := s.lookup(sessionID)
	if state == nil {
		return harness.SourcesPrompt{}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if len(state.skills) == 0 {
		return harness.SourcesPrompt{}
	}
	return harness.SourcesPrompt{Lead: skillsLead, Section: skillsSection, AfterInstructions: skillsCatalog(state.skills)}
}

func (s *Set) lookup(sessionID string) *sessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[sessionID]
}
