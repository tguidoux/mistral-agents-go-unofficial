// Package experimental mirrors mistralai.agents.experimental: public names whose shape is not settled yet. A
// minor release may change or remove a name here, and its changelog entry starts with "Experimental:".
package experimental

import "github.com/tguidoux/mistral-agents-go-unofficial/agents"

// BlokhusSandbox is a sandbox Mistral runs for each session as a Blokhus microVM (Python
// mistralai.agents.experimental.BlokhusSandbox, the class of vibe_agents.sdk.sandbox.blokhus).
type BlokhusSandbox = agents.BlokhusSandbox

// BlokhusVolume is a volume Blokhus mounts in the sandbox (Python BlokhusVolume).
type BlokhusVolume = agents.BlokhusVolume

// BlokhusSandboxOptions are the arguments of BlokhusSandbox.
type BlokhusSandboxOptions = agents.BlokhusSandboxOptions

// NewBlokhusSandbox returns a BlokhusSandbox.
func NewBlokhusSandbox(options BlokhusSandboxOptions) (*BlokhusSandbox, error) {
	return agents.NewBlokhusSandbox(options)
}

// SocketSandbox runs the session's commands and file reads in a sandbox a caller serves on a Unix socket (Python
// mistralai.agents.experimental.SocketSandbox).
type SocketSandbox = agents.SocketSandbox

// SocketSandboxOptions are the arguments of SocketSandbox.
type SocketSandboxOptions = agents.SocketSandboxOptions

// NewSocketSandbox returns a SocketSandbox on the socket at path.
func NewSocketSandbox(path string, options SocketSandboxOptions) (*SocketSandbox, error) {
	return agents.NewSocketSandbox(path, options)
}
