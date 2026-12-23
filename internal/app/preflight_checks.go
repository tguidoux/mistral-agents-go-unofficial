package app

// WorkerSandboxIssues is what the agent tree needs a MistralSandbox for, without one: file uploads and the tools
// that reach the sandbox. A deployed or served worker refuses such an agent.
func WorkerSandboxIssues(app *AgentApp) []string {
	if app.Description == nil || app.Description.Deploy == nil {
		return nil
	}
	if app.Description.Deploy.FileUploads && app.Description.Sandbox == "NoSandbox" {
		return []string{"This agent takes file uploads, which need a sandbox: give it one with agents.WithEnvironment(...)."}
	}
	return nil
}
