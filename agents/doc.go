// Package agents mirrors the Python mistralai-agents SDK (`from mistralai import agents`): build an agent from a
// model, its instructions, tools, hooks, sandboxes, connectors, skills and subagents, then run it in this
// process, serve it to the `agents` CLI, or reach a deployed one.
//
// New builds an Agent from a model name and options. Agent.Run sends one message and returns the TurnState when
// the agent has answered; RunAs decodes the answer into a Go type. Agent.StartSession opens a Session for a
// longer conversation, whose Turns can be steered, interrupted and answered.
//
//	agent, err := agents.New("mistral-large-4", agents.WithTools(weather))
//	if err != nil {
//		return err
//	}
//	state, err := agent.Run(ctx, agents.UserText("What's the weather in Paris?"))
//
// Errors are typed: errors.Is(err, agents.ErrAgents) holds for every SDK error, and errors.As reaches the
// Python-named subclasses (SessionNotFoundError, APIStatusError, ...). Unions such as TurnState, Event and Entry
// are sealed interfaces with an Unknown* member for values a newer server sends.
//
// LoadFrom and Client reach agents deployed on the Agents control plane once package agents/remote is imported;
// agents/testing scripts a model for tests. docs/python-mapping.md maps every Python name to its Go counterpart.
// Version is the mistralai-agents release this package mirrors.
package agents
