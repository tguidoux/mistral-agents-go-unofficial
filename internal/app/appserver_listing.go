package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsinternal"
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/unixjsonrpc"
)

// The listing procedures of the app server, with the payloads of the harness's app_server procedures
// (procedures/session.py: SubagentsListParams, SubagentsListResponse, CatalogListParams, CatalogListResponse) and
// their paging (local_listing.py: newest first, an opaque cursor bound to its listing).

// The listing procedures.
const (
	SubagentsListMethod = "app_server/subagents/list"
	CatalogListMethod   = "app_server/catalog/list"
)

// defaultListPageLimit is a ListPageRequest's default limit.
const defaultListPageLimit = 50

// spawnToolName is the name the history gives the subagent spawn tool.
const spawnToolName = "agents.spawn"

// wireSession is a Session on the app server's wire (harness models/state.py Session).
type wireSession struct {
	ID              string          `json:"id"`
	RootSessionID   string          `json:"rootSessionId"`
	ParentSessionID *string         `json:"parentSessionId"`
	Title           *string         `json:"title"`
	Preview         string          `json:"preview"`
	Status          string          `json:"status"`
	Termination     json.RawMessage `json:"termination"`
	CreatedAt       int64           `json:"createdAt"`
	UpdatedAt       int64           `json:"updatedAt"`
	ArchivedAt      *int64          `json:"archivedAt"`
}

// wireSubagentSession is one item of a subagents listing (harness SubagentSession).
type wireSubagentSession struct {
	Session    wireSession `json:"session"`
	Name       string      `json:"name"`
	ConfigName *string     `json:"configName"`
	AgentPath  string      `json:"agentPath"`
}

// wirePage is one page of a listing (harness Page).
type wirePage[T any] struct {
	Items          []T     `json:"items"`
	NextCursor     *string `json:"nextCursor"`
	PreviousCursor *string `json:"previousCursor"`
}

// listPageRequest is a listing's page request (harness ListPageRequest).
type listPageRequest struct {
	Cursor *string `json:"cursor"`
	Limit  *int    `json:"limit"`
}

// catalogScope is the scope of a catalog listing: roots, direct_children of a parent, or the tree of a root
// (harness RootsScope, DirectChildrenScope, TreeScope).
type catalogScope struct {
	Type            string `json:"type"`
	ParentSessionID string `json:"parentSessionId,omitempty"`
	RootSessionID   string `json:"rootSessionId,omitempty"`
}

// listSubagents lists a Session's direct subagents, newest first, one page at a time.
func (s *LocalSessionServer) listSubagents(ctx context.Context, request procedureRequest) (any, error) {
	var params struct {
		ParentSessionID *string         `json:"parentSessionId"`
		Page            listPageRequest `json:"page"`
	}
	if err := decodeParams(request, &params); err != nil {
		return nil, err
	}
	if params.ParentSessionID == nil {
		return nil, invalidParams(request.method, "parentSessionId: Field required")
	}
	limit, err := pageLimit(request.method, params.Page)
	if err != nil {
		return nil, err
	}
	parentID := *params.ParentSessionID
	infos, err := s.transport.Subagents(ctx, parentID)
	if err != nil {
		return nil, err
	}
	links, err := s.spawnedChildren(ctx, parentID)
	if err != nil {
		return nil, err
	}
	bound := listingContext{Owner: s.listingOwner, Procedure: SubagentsListMethod, Scope: parentID,
		Order: "creation_descending"}
	selected, next, err := pageOf(infos, bound, params.Page.Cursor, limit)
	if err != nil {
		return nil, err
	}
	items := make([]wireSubagentSession, 0, len(selected))
	for _, info := range selected {
		link := links[info.ID]
		items = append(items, wireSubagentSession{Session: toWireSession(info), Name: link.name(),
			ConfigName: link.configName, AgentPath: link.agentPath})
	}
	return wirePage[wireSubagentSession]{Items: items, NextCursor: next}, nil
}

// listCatalog lists the Sessions of a scope, newest first, one page at a time.
func (s *LocalSessionServer) listCatalog(ctx context.Context, request procedureRequest) (any, error) {
	var params struct {
		Scope           *catalogScope   `json:"scope"`
		IncludeArchived bool            `json:"includeArchived"`
		Page            listPageRequest `json:"page"`
	}
	if err := decodeParams(request, &params); err != nil {
		return nil, err
	}
	scope := catalogScope{Type: "roots"}
	if params.Scope != nil {
		scope = *params.Scope
	}
	listing := agents.ListSessionsParams{}
	switch scope.Type {
	case "roots":
		scope = catalogScope{Type: "roots"}
		listing.Scope = agents.ScopeRoots
	case "direct_children":
		if scope.ParentSessionID == "" {
			return nil, invalidParams(request.method, "scope.direct_children.parentSessionId: Field required")
		}
		scope = catalogScope{Type: scope.Type, ParentSessionID: scope.ParentSessionID}
		listing.Scope, listing.Parent = agents.ScopeChildren, scope.ParentSessionID
	case "tree":
		if scope.RootSessionID == "" {
			return nil, invalidParams(request.method, "scope.tree.rootSessionId: Field required")
		}
		scope = catalogScope{Type: scope.Type, RootSessionID: scope.RootSessionID}
		listing.Scope, listing.Root = agents.ScopeTree, scope.RootSessionID
		info, err := s.transport.SessionInfo(ctx, scope.RootSessionID)
		if err != nil {
			return nil, err
		}
		if info.ParentID != nil {
			return nil, procedureError("Tree scope requires a root Session")
		}
	default:
		return nil, invalidParams(request.method, fmt.Sprintf("scope: Input tag %q found using 'type' does not "+
			"match any of the expected tags: 'roots', 'direct_children', 'tree'", scope.Type))
	}
	limit, err := pageLimit(request.method, params.Page)
	if err != nil {
		return nil, err
	}
	infos, err := s.transport.ListSessions(ctx, listing)
	if err != nil {
		return nil, err
	}
	listed := make([]agents.SessionInfo, 0, len(infos))
	for _, info := range infos {
		if params.IncludeArchived || info.ArchivedAt == nil {
			listed = append(listed, info)
		}
	}
	encodedScope, err := json.Marshal(scope)
	if err != nil {
		return nil, err
	}
	bound := listingContext{Owner: s.listingOwner, Procedure: CatalogListMethod,
		Scope: string(encodedScope) + ":" + pythonBool(params.IncludeArchived), Order: "creation_descending"}
	selected, next, err := pageOf(listed, bound, params.Page.Cursor, limit)
	if err != nil {
		return nil, err
	}
	items := make([]wireSession, 0, len(selected))
	for _, info := range selected {
		items = append(items, toWireSession(info))
	}
	return wirePage[wireSession]{Items: items, NextCursor: next}, nil
}

// spawnLink is what the parent's history says of one subagent: the agent path and configuration it was spawned
// with.
type spawnLink struct {
	agentPath  string
	configName *string
}

// name is the subagent's name: the last segment of its agent path.
func (l spawnLink) name() string { return l.agentPath[strings.LastIndexByte(l.agentPath, '/')+1:] }

// spawnedChildren maps each subagent the parent spawned to its link: from the runtime's own record of the tree
// when the transport keeps one, else from the parent's spawn tool calls and their results.
func (s *LocalSessionServer) spawnedChildren(ctx context.Context, parentID string) (map[string]spawnLink, error) {
	if recorded, ok, err := agentsinternal.SubagentLinks(s.transport, parentID); ok || err != nil {
		if err != nil {
			return nil, err
		}
		links := make(map[string]spawnLink, len(recorded))
		for id, link := range recorded {
			var configName *string
			if link.ConfigName != "" {
				configName = &link.ConfigName
			}
			links[id] = spawnLink{agentPath: link.AgentPath, configName: configName}
		}
		return links, nil
	}
	entries, err := s.transport.History(ctx, parentID)
	if err != nil {
		return nil, err
	}
	configs := map[string]*string{}
	links := map[string]spawnLink{}
	for _, entry := range entries {
		switch e := entry.(type) {
		case agents.ToolCallEntry:
			if e.Name != spawnToolName {
				continue
			}
			var arguments struct {
				ConfigName *string `json:"config_name"`
			}
			if json.Unmarshal(e.Arguments, &arguments) == nil && arguments.ConfigName != nil && *arguments.ConfigName != "" {
				configs[e.ToolCallID] = arguments.ConfigName
			}
		case agents.ToolResultEntry:
			if e.Name == nil || *e.Name != spawnToolName || e.IsError {
				continue
			}
			var spawned struct {
				AgentPath string `json:"agent_path"`
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal(e.StructuredContent, &spawned) != nil || spawned.SessionID == "" {
				continue
			}
			links[spawned.SessionID] = spawnLink{agentPath: spawned.AgentPath, configName: configs[e.ToolCallID]}
		}
	}
	return links, nil
}

// listingContext binds a cursor to its listing (harness ListingContext).
type listingContext struct {
	Owner     string `json:"owner"`
	Procedure string `json:"procedure"`
	Scope     string `json:"scope"`
	Order     string `json:"order"`
}

// listingCursor is a cursor's content: its listing and the last Session the previous page gave.
type listingCursor struct {
	Context        listingContext `json:"context"`
	AfterSessionID string         `json:"afterSessionId"`
}

// pageOf selects the page of listed, newest first, after the cursor's Session, and the cursor of the next page.
func pageOf(listed []agents.SessionInfo, bound listingContext, cursor *string, limit int) ([]agents.SessionInfo,
	*string, error) {
	if cursor != nil {
		after, err := decodeListingCursor(*cursor, bound)
		if err != nil {
			return nil, nil, err
		}
		index := -1
		for i, info := range listed {
			if info.ID == after {
				index = i
				break
			}
		}
		if index < 0 {
			return nil, nil, procedureError(fmt.Sprintf("Unknown local Session %s", pyRepr(after)))
		}
		listed = listed[index+1:]
	}
	if len(listed) <= limit {
		return listed, nil, nil
	}
	selected := listed[:limit]
	next, err := encodeListingCursor(bound, selected[len(selected)-1].ID)
	if err != nil {
		return nil, nil, err
	}
	return selected, &next, nil
}

func encodeListingCursor(bound listingContext, sessionID string) (string, error) {
	payload, err := json.Marshal(listingCursor{Context: bound, AfterSessionID: sessionID})
	if err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(payload), nil
}

func decodeListingCursor(cursor string, bound listingContext) (string, error) {
	raw, err := base64.URLEncoding.DecodeString(cursor)
	var payload listingCursor
	if err != nil || json.Unmarshal(raw, &payload) != nil {
		return "", procedureError("Invalid Session listing cursor")
	}
	if payload.Context != bound {
		return "", procedureError("Session listing cursor belongs to another listing")
	}
	return payload.AfterSessionID, nil
}

// procedureError is a refusal of the local Session host, answered as the Python app server answers an exception
// with no Session API error of its own.
func procedureError(message string) error {
	return &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: "LocalSessionProcedureError: " + message,
		Data: map[string]any{"error": "SessionProcedureError"}}
}

func invalidParams(method, detail string) error {
	return &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: "invalid " + method + " params: " + detail}
}

// decodeParams decodes a procedure's params into v; fields v does not have are ignored, as the harness's models do.
func decodeParams(request procedureRequest, v any) error {
	encoded, err := json.Marshal(request.params)
	if err != nil {
		return err
	}
	if request.params == nil {
		encoded = []byte("{}")
	}
	if err := json.Unmarshal(encoded, v); err != nil {
		return invalidParams(request.method, err.Error())
	}
	return nil
}

// pageLimit is the page's limit: 50 by default, at least 1.
func pageLimit(method string, page listPageRequest) (int, error) {
	if page.Limit == nil {
		return defaultListPageLimit, nil
	}
	if *page.Limit < 1 {
		return 0, invalidParams(method, "page.limit: Input should be greater than or equal to 1")
	}
	return *page.Limit, nil
}

func pythonBool(value bool) string {
	if value {
		return "True"
	}
	return "False"
}

func pyRepr(value string) string { return "'" + strings.ReplaceAll(value, "'", `\'`) + "'" }

// toWireSession writes a Session's description as the app server's wire Session.
func toWireSession(info agents.SessionInfo) wireSession {
	session := wireSession{ID: info.ID, RootSessionID: info.RootID, ParentSessionID: info.ParentID, Title: info.Title,
		Status: string(info.Status), Termination: wireTermination(info.Termination),
		CreatedAt: info.CreatedAt.UnixMilli(), UpdatedAt: info.UpdatedAt.UnixMilli()}
	if info.ArchivedAt != nil {
		archived := info.ArchivedAt.UnixMilli()
		session.ArchivedAt = &archived
	}
	return session
}

// wireTermination writes a termination as the harness's (session_values.py CompletedTermination, ...).
func wireTermination(termination agents.Termination) json.RawMessage {
	var value any
	switch t := termination.(type) {
	case nil:
		return json.RawMessage("null")
	case agents.CompletedTermination:
		value = struct {
			Outcome    string             `json:"outcome"`
			Output     any                `json:"output"`
			StopReason *agents.StopReason `json:"stopReason"`
		}{"completed", nil, t.StopReason}
	case agents.CancelledTermination:
		value = struct {
			Outcome string  `json:"outcome"`
			Reason  *string `json:"reason"`
			Cause   *string `json:"cause"`
		}{"cancelled", nil, t.Cause}
	case agents.FailedTermination:
		details := t.Error.Details
		if len(details) == 0 {
			details = json.RawMessage("null")
		}
		value = struct {
			Outcome string `json:"outcome"`
			Error   struct {
				Message   string          `json:"message"`
				Code      *string         `json:"code"`
				Retryable bool            `json:"retryable"`
				Details   json.RawMessage `json:"details"`
			} `json:"error"`
		}{Outcome: "failed", Error: struct {
			Message   string          `json:"message"`
			Code      *string         `json:"code"`
			Retryable bool            `json:"retryable"`
			Details   json.RawMessage `json:"details"`
		}{t.Error.Message, t.Error.Code, t.Error.Retryable, details}}
	case agents.UnknownTermination:
		value = t.Raw
	default:
		value = t
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("null")
	}
	return encoded
}

// fromWireSession reads an app server's wire Session as a Session's description.
func fromWireSession(session wireSession) (agents.SessionInfo, error) {
	info := agents.SessionInfo{ID: session.ID, ParentID: session.ParentSessionID, RootID: session.RootSessionID,
		Title: session.Title, Status: agents.SessionStatus(session.Status),
		CreatedAt: time.UnixMilli(session.CreatedAt).UTC(), UpdatedAt: time.UnixMilli(session.UpdatedAt).UTC()}
	if session.ArchivedAt != nil {
		archived := time.UnixMilli(*session.ArchivedAt).UTC()
		info.ArchivedAt = &archived
	}
	termination, err := fromWireTermination(session.Termination)
	if err != nil {
		return agents.SessionInfo{}, fmt.Errorf("session %s termination: %w", session.ID, err)
	}
	info.Termination = termination
	return info, nil
}

// fromWireTermination reads a harness termination, an outcome this SDK does not know as UnknownTermination.
func fromWireTermination(raw json.RawMessage) (agents.Termination, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	var outcome string
	_ = json.Unmarshal(fields["outcome"], &outcome)
	switch outcome {
	case "completed":
		var completed struct {
			StopReason *agents.StopReason `json:"stopReason"`
		}
		if err := json.Unmarshal(raw, &completed); err != nil {
			return nil, err
		}
		return agents.CompletedTermination{StopReason: completed.StopReason}, nil
	case "cancelled":
		var cancelled struct {
			Cause *string `json:"cause"`
		}
		if err := json.Unmarshal(raw, &cancelled); err != nil {
			return nil, err
		}
		return agents.CancelledTermination{Cause: cancelled.Cause}, nil
	case "failed":
		var failed struct {
			Error agents.ProtocolError `json:"error"`
		}
		if err := json.Unmarshal(raw, &failed); err != nil {
			return nil, err
		}
		if string(failed.Error.Details) == "null" {
			failed.Error.Details = nil
		}
		return agents.FailedTermination{Error: failed.Error}, nil
	}
	return agents.UnknownTermination{Outcome: outcome, Raw: fields}, nil
}

// newListingOwner is a random identity for the cursors of one server.
func newListingOwner() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
