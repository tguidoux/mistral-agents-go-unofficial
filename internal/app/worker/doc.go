// Package worker is the durable worker of a deployed agent (Python vibe_agents.sdk.app.worker and the
// session_workflow): it serves each Session as a Temporal Workflow whose Updates and signal carry the Session
// commands (send message, start turn, steer, interrupt, cancel, callback answers, instructions, subagents), whose
// activities run the turns on the harness, and which keeps the Session's limits and continues as new with its
// conversation. Run starts a worker for one agent, or a shared worker that compiles the agent each Session's start
// input names.
package worker
