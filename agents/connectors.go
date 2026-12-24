package agents

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Connectors mirror mistralai.workflows.plugins.mistralai.connectors (ConnectorSlot, connector) and
// vibe_agents.sdk.authoring.connector_selection (AllConnectors).

// ConnectorRunAs is who a connector acts as: "auto" (the session user) or "deployment" (the deployment's service
// account).
type ConnectorRunAs string

// The connector identities.
const (
	ConnectorRunAsAuto       ConnectorRunAs = "auto"
	ConnectorRunAsDeployment ConnectorRunAs = "deployment"
)

// AgentConnector is an entry of Agent connectors: a *Connector or an *AllConnectors.
type AgentConnector interface{ agentConnector() }

// Connector is one Mistral connector the agent uses (Python ConnectorSlot).
type Connector struct {
	ConnectorName   string
	RunAs           ConnectorRunAs
	RunAsExplicit   bool
	AutoAuth        bool
	CredentialsName *string
	AllowMCPUI      bool
}

// ConnectorOption configures a connector.
type ConnectorOption func(*Connector)

// ConnectorAs sets who the connector acts as.
func ConnectorAs(runAs ConnectorRunAs) ConnectorOption {
	return func(c *Connector) { c.RunAs = runAs; c.RunAsExplicit = true }
}

// ConnectorAutoAuth sets whether the session asks the user to sign in when the connector needs it. On by default.
func ConnectorAutoAuth(autoAuth bool) ConnectorOption {
	return func(c *Connector) { c.AutoAuth = autoAuth }
}

// ConnectorCredentials names the credentials the connector uses.
func ConnectorCredentials(name string) ConnectorOption {
	return func(c *Connector) { c.CredentialsName = &name }
}

// ConnectorMCPUI lets the connector's tools show MCP UI.
func ConnectorMCPUI(allow bool) ConnectorOption { return func(c *Connector) { c.AllowMCPUI = allow } }

// NewConnector is agents.connector(name): the Mistral connector name.
func NewConnector(name string, opts ...ConnectorOption) (*Connector, error) {
	connector := &Connector{ConnectorName: name, RunAs: ConnectorRunAsAuto, AutoAuth: true}
	for _, opt := range opts {
		opt(connector)
	}
	if connector.RunAs != ConnectorRunAsAuto && connector.RunAs != ConnectorRunAsDeployment {
		if connector.RunAs == "executor" {
			return nil, NewSdkError("Invalid connector run_as 'executor'; it is for SDK clients only, expected " +
				"'auto' or 'deployment'")
		}
		return nil, sdkErrorf("Invalid connector run_as %s; expected 'auto', 'deployment', or None",
			pyfmt.Repr(string(connector.RunAs)))
	}
	return connector, nil
}

func (*Connector) agentConnector() {}

// AllConnectors gives the agent every connector of the workspace (Python agents.all_connectors()).
type AllConnectors struct {
	Exclude       []string
	MaxConnectors *int
	AutoAuth      bool
	AllowMCPUI    bool
}

// clone is a copy of a, or nil.
func (a *AllConnectors) clone() *AllConnectors {
	if a == nil {
		return nil
	}
	copied := *a
	copied.Exclude = slices.Clone(a.Exclude)
	copied.MaxConnectors = clonePointer(a.MaxConnectors)
	return &copied
}

func (*AllConnectors) agentConnector() {}

// AllConnectorsOption configures AllConnectors.
type AllConnectorsOption func(*AllConnectors)

// ExcludeConnectors leaves the named connectors out.
func ExcludeConnectors(names ...string) AllConnectorsOption {
	return func(a *AllConnectors) { a.Exclude = append(a.Exclude, names...) }
}

// MaxConnectors caps the number of connectors, in catalog order.
func MaxConnectors(n int) AllConnectorsOption { return func(a *AllConnectors) { a.MaxConnectors = &n } }

// AllConnectorsAutoAuth sets whether the session asks the user to sign in. On by default.
func AllConnectorsAutoAuth(autoAuth bool) AllConnectorsOption {
	return func(a *AllConnectors) { a.AutoAuth = autoAuth }
}

// AllConnectorsMCPUI lets the connectors' tools show MCP UI.
func AllConnectorsMCPUI(allow bool) AllConnectorsOption {
	return func(a *AllConnectors) { a.AllowMCPUI = allow }
}

// NewAllConnectors is agents.all_connectors(...).
func NewAllConnectors(opts ...AllConnectorsOption) (*AllConnectors, error) {
	selection := &AllConnectors{AutoAuth: true}
	for _, opt := range opts {
		opt(selection)
	}
	for _, name := range selection.Exclude {
		if strings.TrimSpace(name) == "" {
			return nil, NewSdkError("all_connectors(exclude=...) must not contain blank connector names")
		}
	}
	if selection.MaxConnectors != nil && *selection.MaxConnectors < 1 {
		return nil, NewSdkError("all_connectors(max_connectors=...) must be at least 1")
	}
	return selection, nil
}

// Admits reports whether the selection admits the connector.
func (a *AllConnectors) Admits(name string) bool { return !slices.Contains(a.Exclude, name) }

func catalogCompare(a, b string) int {
	return cmp.Or(cmp.Compare(strings.ToLower(a), strings.ToLower(b)), cmp.Compare(a, b))
}

// Candidates are the admitted connectors among names, unique and in catalog order.
func (a *AllConnectors) Candidates(names []string) []string {
	var out []string
	for _, name := range names {
		if a.Admits(name) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.SortFunc(out, catalogCompare)
	return out
}

// Cap keeps at most MaxConnectors of names, in catalog order.
func (a *AllConnectors) Cap(names []string) []string {
	ordered := slices.Clone(names)
	slices.SortFunc(ordered, catalogCompare)
	if a.MaxConnectors != nil && len(ordered) > *a.MaxConnectors {
		ordered = ordered[:*a.MaxConnectors]
	}
	return ordered
}

// splitConnectors separates the named connectors from the selection, and checks them together.
func splitConnectors(entries []AgentConnector, owner string) ([]*Connector, *AllConnectors, error) {
	var slots []*Connector
	var discovery *AllConnectors
	for _, entry := range entries {
		switch e := entry.(type) {
		case *AllConnectors:
			if e == nil {
				return nil, nil, sdkErrorf("%s connectors must be agents.connector(...) or agents.all_connectors(...)", owner)
			}
			if discovery != nil {
				return nil, nil, sdkErrorf("%s connectors accept at most one all_connectors() selection; merge them "+
					"into one all_connectors(...)", owner)
			}
			discovery = e
		case *Connector:
			if e == nil {
				return nil, nil, sdkErrorf("%s connectors must be agents.connector(...) or agents.all_connectors(...)", owner)
			}
			slots = append(slots, e)
		default:
			return nil, nil, sdkErrorf("%s connectors must be agents.connector(...) or agents.all_connectors(...)", owner)
		}
	}
	if problem := connectorDeclarationError(slots, discovery, owner); problem != "" {
		return nil, nil, NewSdkError(problem)
	}
	return slots, discovery, nil
}

func connectorLabels(connectors []*Connector) string {
	labels := make([]string, len(connectors))
	for i, connector := range connectors {
		labels[i] = fmt.Sprintf("connector(%s)", pyfmt.Repr(connector.ConnectorName))
	}
	return strings.Join(labels, ", ")
}

// gatewayConnectorNames are the connectors the Connectors Gateway serves as the session user.
var gatewayConnectorNames = []string{"web_search", "unified_search"}

func connectorDeclarationError(connectors []*Connector, selection *AllConnectors, owner string) string {
	counts := map[string]int{}
	for _, connector := range connectors {
		counts[connector.ConnectorName]++
	}
	var duplicates []string
	for name, count := range counts {
		if count > 1 {
			duplicates = append(duplicates, name)
		}
	}
	if len(duplicates) > 0 {
		slices.Sort(duplicates)
		return fmt.Sprintf("%s connectors declare %s more than once; declare each connector once", owner,
			pyfmt.JoinRepr(duplicates, ", "))
	}
	var asking, notAsking, asDeployment, asUser []*Connector
	for _, connector := range connectors {
		if connector.AutoAuth {
			asking = append(asking, connector)
		} else {
			notAsking = append(notAsking, connector)
		}
		if connector.RunAs == ConnectorRunAsDeployment {
			asDeployment = append(asDeployment, connector)
		} else {
			asUser = append(asUser, connector)
		}
	}
	if selection != nil && len(asking) > 0 && !selection.AutoAuth {
		return fmt.Sprintf("%s connectors must all use the same auto_auth, and all_connectors(auto_auth=False) cannot "+
			"be overridden by a named connector; pass auto_auth=False to %s too", owner, connectorLabels(asking))
	}
	if len(notAsking) > 0 && (len(asking) > 0 || (selection != nil && selection.AutoAuth)) {
		return fmt.Sprintf("%s connectors must all use the same auto_auth, but %s set auto_auth=False and the others "+
			"leave it True; set the same value on every connector", owner, connectorLabels(notAsking))
	}
	if len(asDeployment) == 0 {
		return ""
	}
	if selection != nil {
		return fmt.Sprintf("%s connectors cannot combine all_connectors() with run_as='deployment' %s: "+
			"all_connectors() runs every connector as the session user. Drop run_as='deployment', or replace "+
			"all_connectors() with the connectors you need, each with run_as='deployment'", owner,
			connectorLabels(asDeployment))
	}
	if len(asUser) > 0 {
		return fmt.Sprintf("%s connectors must all use the same run_as, but %s set run_as='deployment' and %s do not; "+
			"set the same value on every connector", owner, connectorLabels(asDeployment), connectorLabels(asUser))
	}
	return ""
}

func connectorsNeedProgrammaticToolCalling(owner string, subagent bool) error {
	removal := "remove the connectors"
	if subagent {
		removal = "set connectors=[] on it"
	}
	return sdkErrorf("%s has connectors but programmatic_tool_calling is off: the model reaches connector tools only "+
		"through search_tool_functions. Turn programmatic_tool_calling back on, or %s", owner, removal)
}
