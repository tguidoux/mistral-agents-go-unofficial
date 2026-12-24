package agents

import (
	"encoding/json"
	"fmt"
	"math"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// LLMProvider is a built-in model provider (Python authoring.types.LLMProvider).
type LLMProvider string

// The built-in providers.
const (
	ProviderMistral   LLMProvider = "mistral"
	ProviderOpenAI    LLMProvider = "openai"
	ProviderAnthropic LLMProvider = "anthropic"
)

func (p LLMProvider) valid() bool {
	return p == ProviderMistral || p == ProviderOpenAI || p == ProviderAnthropic
}

// PermissionMode says which tool calls need an approval: "auto" runs every call the agent's permission policy
// allows, "ask" opens an approval for each call, and "deny" refuses them.
type PermissionMode string

// The permission modes.
const (
	PermissionModeAuto PermissionMode = "auto"
	PermissionModeAsk  PermissionMode = "ask"
	PermissionModeDeny PermissionMode = "deny"
)

func (m PermissionMode) valid() bool {
	return m == PermissionModeAuto || m == PermissionModeAsk || m == PermissionModeDeny
}

// ReasoningEffort is how much the model reasons before it answers.
type ReasoningEffort string

// The reasoning efforts.
const (
	ReasoningEffortOff     ReasoningEffort = "off"
	ReasoningEffortNone    ReasoningEffort = "none"
	ReasoningEffortMinimal ReasoningEffort = "minimal"
	ReasoningEffortLow     ReasoningEffort = "low"
	ReasoningEffortMedium  ReasoningEffort = "medium"
	ReasoningEffortHigh    ReasoningEffort = "high"
	ReasoningEffortXHigh   ReasoningEffort = "xhigh"
	ReasoningEffortMax     ReasoningEffort = "max"
)

func (r ReasoningEffort) valid() bool {
	switch r {
	case ReasoningEffortOff, ReasoningEffortNone, ReasoningEffortMinimal, ReasoningEffortLow,
		ReasoningEffortMedium, ReasoningEffortHigh, ReasoningEffortXHigh, ReasoningEffortMax:
		return true
	}
	return false
}

// ToolErrors is what the model sees when a tool fails with an error that is not a *ToolError: a generic message
// ("hide"), "<type>: <message>" ("show"), or the turn fails ("raise").
type ToolErrors string

// The tool error policies.
const (
	ToolErrorsHide  ToolErrors = "hide"
	ToolErrorsShow  ToolErrors = "show"
	ToolErrorsRaise ToolErrors = "raise"
)

// DefaultToolErrors is the policy of an agent that sets none.
const DefaultToolErrors = ToolErrorsHide

// UnexpectedToolErrorText is what the model reads about a failed tool under ToolErrorsHide.
const UnexpectedToolErrorText = "The tool failed with an unexpected error."

func (t ToolErrors) valid() bool {
	return t == ToolErrorsHide || t == ToolErrorsShow || t == ToolErrorsRaise
}

// SandboxAccess is how much of the sandbox a model reaches: "none", "files" or "full".
type SandboxAccess string

// The sandbox access levels, in increasing order.
const (
	SandboxAccessNone  SandboxAccess = "none"
	SandboxAccessFiles SandboxAccess = "files"
	SandboxAccessFull  SandboxAccess = "full"
)

var sandboxAccessLevels = []SandboxAccess{SandboxAccessNone, SandboxAccessFiles, SandboxAccessFull}

func (a SandboxAccess) rank() int {
	for i, level := range sandboxAccessLevels {
		if level == a {
			return i
		}
	}
	return -1
}

const sandboxAccessLevelsRepr = "('none', 'files', 'full')"

// MinTemperature and MaxTemperature bound the temperature every built-in provider accepts.
const (
	MinTemperature = 0.0
	MaxTemperature = 2.0
)

func checkTemperature(temperature *float64, owner string) error {
	if temperature == nil {
		return nil
	}
	t := *temperature
	if math.IsNaN(t) || t < MinTemperature || t > MaxTemperature {
		return sdkErrorf("%s temperature must be between %s and %s, got %s",
			owner, pyfmt.FormatG(MinTemperature), pyfmt.FormatG(MaxTemperature), pyfmt.FloatRepr(t))
	}
	return nil
}

// MaxProgramTimeoutSeconds is the longest program_timeout_seconds an agent may set: 4 hours.
const MaxProgramTimeoutSeconds = 4 * 60 * 60

// BashTimeout is how long a bash command may run. Experimental.
type BashTimeout struct {
	DefaultSeconds int64 `json:"default_seconds"`
	MaxSeconds     int64 `json:"max_seconds"`
}

// UnmarshalJSON reads the timeout and ignores a field it does not have, as Python's BashTimeout does, inside
// settings that refuse one.
func (b *BashTimeout) UnmarshalJSON(data []byte) error {
	type plain BashTimeout
	return json.Unmarshal(data, (*plain)(b))
}

const maxSafeInteger = 9007199254740991

// Validate checks the timeouts as Python's BashTimeout model does.
func (b BashTimeout) Validate() error {
	for _, field := range []struct {
		name  string
		value int64
	}{{"default_seconds", b.DefaultSeconds}, {"max_seconds", b.MaxSeconds}} {
		if field.value <= 0 {
			return sdkErrorf("BashTimeout %s: Input should be greater than 0", field.name)
		}
		if field.value > maxSafeInteger {
			return sdkErrorf("BashTimeout %s: Input should be less than or equal to %d", field.name, maxSafeInteger)
		}
	}
	if b.DefaultSeconds > b.MaxSeconds {
		return NewSdkError("default_seconds must be less than or equal to max_seconds")
	}
	return nil
}

// ProgrammaticToolCallingConfig is the options of programmatic tool calling.
type ProgrammaticToolCallingConfig struct {
	// Sleep exposes tools.self.sleep to programs. Defaults to true.
	Sleep bool `json:"sleep"`
}

// ProgrammaticToolCalling is the programmatic_tool_calling switch of Builtins: on, off, or on with options. On the
// wire it is a bool, or an object for options.
type ProgrammaticToolCalling struct {
	Enabled bool
	Config  *ProgrammaticToolCallingConfig
}

// ProgrammaticToolCallingOn turns programmatic tool calling on.
func ProgrammaticToolCallingOn() *ProgrammaticToolCalling {
	return &ProgrammaticToolCalling{Enabled: true}
}

// ProgrammaticToolCallingOff turns programmatic tool calling off.
func ProgrammaticToolCallingOff() *ProgrammaticToolCalling { return &ProgrammaticToolCalling{} }

// ProgrammaticToolCallingWith turns programmatic tool calling on with options.
func ProgrammaticToolCallingWith(config ProgrammaticToolCallingConfig) *ProgrammaticToolCalling {
	return &ProgrammaticToolCalling{Enabled: true, Config: &config}
}

// MarshalJSON writes a bool, or the options object.
func (p ProgrammaticToolCalling) MarshalJSON() ([]byte, error) {
	if p.Config != nil {
		return json.Marshal(p.Config)
	}
	return json.Marshal(p.Enabled)
}

// UnmarshalJSON reads a bool or an options object.
func (p *ProgrammaticToolCalling) UnmarshalJSON(data []byte) error {
	var enabled bool
	if err := json.Unmarshal(data, &enabled); err == nil {
		*p = ProgrammaticToolCalling{Enabled: enabled}
		return nil
	}
	config := ProgrammaticToolCallingConfig{Sleep: true}
	if err := decodeStrict(data, &config); err != nil {
		return fmt.Errorf("programmatic_tool_calling takes a bool or an object: %w", err)
	}
	*p = ProgrammaticToolCalling{Enabled: true, Config: &config}
	return nil
}

// clone is a deep copy of b, or nil.
func (b *Builtins) clone() *Builtins {
	if b == nil {
		return nil
	}
	copied := *b
	copied.Skills = clonePointer(b.Skills)
	copied.Subagents = clonePointer(b.Subagents)
	copied.BackgroundProcesses = clonePointer(b.BackgroundProcesses)
	if b.ProgrammaticToolCalling != nil {
		programmatic := *b.ProgrammaticToolCalling
		programmatic.Config = clonePointer(programmatic.Config)
		copied.ProgrammaticToolCalling = &programmatic
	}
	return &copied
}

// Builtins switches the agent's built-in tools. A nil field keeps its default: every switch on, and background
// processes when the host supports them. A Subagent's Builtins overrides only the fields it sets.
type Builtins struct {
	Skills                  *bool                    `json:"skills,omitempty"`
	Subagents               *bool                    `json:"subagents,omitempty"`
	ProgrammaticToolCalling *ProgrammaticToolCalling `json:"programmatic_tool_calling,omitempty"`
	BackgroundProcesses     *bool                    `json:"background_processes,omitempty"`
	// WakeIdleOnCommands is experimental: input from work the agent started starts a turn in the idle agent.
	WakeIdleOnCommands bool `json:"wake_idle_on_commands,omitempty"`
}

// BuiltinsNone turns every built-in off.
func BuiltinsNone() *Builtins {
	return &Builtins{
		Skills:                  Bool(false),
		Subagents:               Bool(false),
		ProgrammaticToolCalling: ProgrammaticToolCallingOff(),
		BackgroundProcesses:     Bool(false),
	}
}

// Bool returns a pointer to v, for the optional fields of the SDK's structs.
func Bool(v bool) *bool { return &v }

// Int returns a pointer to v.
func Int(v int) *int { return &v }

// Float returns a pointer to v.
func Float(v float64) *float64 { return &v }

// String returns a pointer to v.
func String(v string) *string { return &v }

// resolvedBuiltins is the effective switches of a Builtins, as the Harness BuiltinsConfig.
type resolvedBuiltins struct {
	skills              bool
	subagents           bool
	programmatic        bool
	backgroundProcesses *bool
}

func (b *Builtins) resolve() resolvedBuiltins {
	return defaultBuiltins().overlay(b)
}

func defaultBuiltins() resolvedBuiltins {
	return resolvedBuiltins{skills: true, subagents: true, programmatic: true}
}

func (r resolvedBuiltins) overlay(b *Builtins) resolvedBuiltins {
	if b == nil {
		return r
	}
	if b.Skills != nil {
		r.skills = *b.Skills
	}
	if b.Subagents != nil {
		r.subagents = *b.Subagents
	}
	if b.ProgrammaticToolCalling != nil {
		r.programmatic = b.ProgrammaticToolCalling.Enabled
	}
	if b.BackgroundProcesses != nil {
		r.backgroundProcesses = b.BackgroundProcesses
	}
	return r
}

func (r resolvedBuiltins) validate() error {
	if r.programmatic {
		return nil
	}
	if r.subagents {
		return NewSdkError("builtins.subagents requires builtins.programmatic_tool_calling; set subagents to false")
	}
	if r.backgroundProcesses != nil && *r.backgroundProcesses {
		return NewSdkError("builtins.background_processes requires builtins.programmatic_tool_calling")
	}
	return nil
}

// Validate checks the switches as the Harness does: subagents and background processes need programmatic tool
// calling.
func (b *Builtins) Validate() error {
	if b != nil && b.WakeIdleOnCommands {
		warnExperimental("Builtins.wake_idle_on_commands")
	}
	return b.resolve().validate()
}
