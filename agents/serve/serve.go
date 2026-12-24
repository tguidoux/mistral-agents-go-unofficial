// Package serve lets a Go project's binary serve its agent: import it for its side effect, and agents.Serve
// serves the agent's Sessions on a Unix socket as `agents app-server` does. A project's main.go ends with:
//
//	import _ "github.com/tguidoux/mistral-agents-go-unofficial/agents/serve"
//
//	func main() { ...; agents.Serve(ctx, agent) }
package serve

import (
	"context"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

func init() {
	agents.RegisterServer(server{})
}

type server struct{}

// Serve serves agent's Sessions on socketPath until ctx is done.
func (server) Serve(ctx context.Context, agent *agents.Agent, socketPath, environmentSocket string,
	onReady func(agents.Ready)) error {
	return app.ServeApp(ctx, agent, socketPath, environmentSocket, func(ready app.AppServerReady) {
		if onReady != nil {
			onReady(agents.Ready{Socket: ready.Socket, AgentName: ready.AgentName, SDKVersion: ready.SDKVersion, PID: ready.PID})
		}
	})
}
