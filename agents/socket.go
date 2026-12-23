package agents

import "strings"

// SocketSandbox runs the session's commands and file reads in a sandbox a caller serves on a Unix socket, the
// agent socket protocol of Vibe. Only the socket's path is serialized, so a restored copy reaches the same server.
// The network is the caller's sandbox's to restrict, not the SDK's: the policy is Network.all(). Experimental.
// Python mistralai.agents.experimental.SocketSandbox.
type SocketSandbox struct {
	sandboxBase
	// Path is the environment socket the caller serves.
	Path string
}

// SocketSandboxOptions are the arguments of SocketSandbox.
type SocketSandboxOptions struct {
	Hooks  []SandboxHook
	Access SandboxAccess
}

// NewSocketSandbox returns a SocketSandbox on the socket at path.
func NewSocketSandbox(path string, options SocketSandboxOptions) (*SocketSandbox, error) {
	warnExperimental("SocketSandbox")
	if strings.TrimSpace(path) == "" {
		return nil, NewSdkError("SocketSandbox needs the path of the environment socket it serves")
	}
	network := AllNetwork()
	base, err := newSandboxBase(sandboxRules{name: "SocketSandbox", networks: []NetworkMode{NetworkAll},
		supportedAccess: SandboxAccessFull}, &network, nil, options.Hooks, options.Access)
	if err != nil {
		return nil, err
	}
	return &SocketSandbox{sandboxBase: base, Path: path}, nil
}

// SupportsBackgroundProcesses is false: the socket protocol keeps no process between commands.
func (*SocketSandbox) SupportsBackgroundProcesses() bool { return false }
