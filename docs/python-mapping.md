# Python → Go name mapping

Every public name of `mistralai.agents` (`mistralai/agents/__init__.py`, `__all__`, mistralai-agents 1.2.1) and its
Go counterpart in package `agents` (`github.com/tguidoux/mistral-agents-go-unofficial/agents`), unless another package is
named. The **runtime** section lists the execution layer (sessions, turns, the client, the local runtime): local
sessions run in-process on `internal/harness`; deployed agents run on the Agents control plane through
`internal/transport/remote`, registered as the backend of package `agents` by `agents/remote`.

Conventions used throughout (see [porting.md](porting.md)):

- Keyword arguments become functional options (`agents.New(model, agents.WithX(...))`) or an `...Options` struct for
  the sandbox and subagent constructors.
- Validation errors Python raises as `SdkError` / `ValueError` / `TypeError` are returned as `*agents.SdkError`
  (or a subclass), with the same message text.
- Unions are sealed interfaces with an `Unknown*` member and a `Decode*` function that reads the discriminator.
- The 1.1 deprecated aliases (`Tool`, `Context`, `HookSession`, `Harness`, `RemoteSession*Error`, ...) are not ported.

## Modules

| Python | Go |
|--------|----|
| `agents` (module) | package `agents` |
| `pattern` | `agents/pattern` (`tool`, `connector`, `hook`, `sandbox_hook`) |
| `experimental.pattern` | `agents/experimental/pattern` (`tool`, `connector`) |
| `redaction` | `agents/redaction`; `agents.RedactionPolicy` + `agents.WithRedaction` for `Agent(redaction=)` |
| `testing` | `agents/testing` (import it under another name, such as `script`, next to the standard `testing`) |

## Agent and settings

| Python | Go |
|--------|----|
| `Agent` | `*agents.Agent`, built with `agents.New(model, opts...)`; copy with `agent.With(opts...)` / `agent.WithModel(...)` |
| `Agent(instructions=)` | `agents.WithInstructions` |
| `Agent(keyed_instructions=)` | `agents.WithKeyedInstruction(key, content)` / `agents.WithKeyedInstructions(agents.KeyedInstructions{...})` (ordered, as the Python dict) |
| `Agent(provider=)` | `agents.WithProvider(agents.ProviderMistral \| ProviderOpenAI \| ProviderAnthropic)` |
| `Agent(completion=)` | `agents.WithCompletion(agents.CompletionConfig)`; `agents.ProviderCompletionConfig` for a wire config |
| `Agent(name=)` | `agents.WithName` |
| `Agent(max_iterations=)` | `agents.WithMaxIterations` |
| `Agent(first_output_timeout_seconds=)` | `agents.WithFirstOutputTimeout` |
| `Agent(bash_timeout=)` | `agents.WithBashTimeout(agents.BashTimeout{...})` |
| `Agent(builtins=)` | `agents.WithBuiltins(agents.Builtins{...})` |
| `Agent(permission_mode=)` | `agents.WithPermissionMode` |
| `Agent(permission_policy=)` | `agents.WithPermissionPolicy` |
| `Agent(auto_compact_threshold=)` | `agents.WithAutoCompactThreshold` |
| `Agent(description=)` | `agents.WithDescription` |
| `Agent(reasoning_effort=)` | `agents.WithReasoningEffort` |
| `Agent(temperature=)` | `agents.WithTemperature` |
| `Agent(output_type=)` | `agents.WithOutputType[T]()` / `agents.WithOutputSchema(json)`; decode with `agents.CompletedOutput[T]` |
| `Agent(subagents=)` | `agents.WithSubagents` |
| `Agent(subagent_policy=)` | `agents.WithSubagentPolicy` (zero fields take their defaults) |
| `Agent(tool_errors=)` | `agents.WithToolErrors(agents.ToolErrorsHide \| Show \| Raise)` |
| `Agent(tools=)` | `agents.WithTools(...agents.Tool)` |
| `Agent(environment=)` | `agents.WithEnvironment(agents.Sandbox)` |
| `Agent(connectors=)` | `agents.WithConnectors(...agents.AgentConnector)` |
| `Agent(mcps=)` | `agents.WithMCPs(map[string]*agents.RemoteMCP)` |
| `Agent(skills=)` | `agents.WithSkills(...agents.AgentSkill)` |
| `Agent(hooks=)` | `agents.WithHooks(...*agents.Hook)` |
| `Agent(guardrails=)` | `agents.WithGuardrails(...*agents.Hook)` |
| `Agent(secrets=)` | `agents.WithSecrets(map[string]agents.MistralSecret)` |
| `Agent(redaction=)` | `agents.WithRedaction(...agents.RedactionPolicy)` |
| `Agent(file_uploads=)` | `agents.WithFileUploads` |
| `Agent(max_identical_tool_failures=)` | `agents.WithMaxIdenticalToolFailures` |
| `Agent(compaction_completion=)` | `agents.WithCompactionCompletion` |
| `Agent(stream_idle_timeout_seconds=)` | `agents.WithStreamIdleTimeout` |
| `Agent(program_timeout_seconds=)` | `agents.WithProgramTimeout` |
| `Agent(channels=)` | `agents.WithChannels(declared)` with `declared` a `*channels.Channels` (`channels.New(inbounds, outbounds)`); `agent.Channels()` |
| `Agent.run` | `agent.Run(ctx, content, opts...) (agents.TurnState, error)`; `Agent.run(output_type=T)` is `agents.RunAs[T](ctx, agent, content, opts...)` or `agents.WithOutput(schema)` / `agents.WithOutputOf[T]()` |
| `Agent.run(on_approval=, on_sign_in=, on_client_tool=, on_event=, idempotency_key=, timeout=)` | `agents.OnApproval`, `agents.OnSignIn`, `agents.OnClientTool` / `agents.OnClientToolFunc`, `agents.OnEvent`, `agents.WithIdempotencyKey`, `agents.WithTimeout` |
| `Agent.start_session` | `agent.StartSession(ctx, opts...)` (+ `agents.WithHistory(...)`); `channels=` is `agents.WithSessionChannels(declared)` (checked; a local session holds them through a testing hub); `session_inputs=` is `agents.WithSessionInputs(map[string]agents.SessionInput{...})` and `agent=` is `agents.WithSessionAgent(agents.SessionAgentCustomization{...})` |
| `agents.Depends()` on a hook method | `Hook.Depends` (one declaration for all the hook's points) |
| `Agent.session` | `agent.Session(id, opts...)` (sends nothing); `agent.GetSession(ctx, id, opts...)` also checks it exists |
| `Agent.override(model=)` | `agent.Override(*testing.ScriptedModel)` (`SdkError` on a deployment handle) |
| `Agent.model_copy(update=)` | `agent.With(opts...)` / `agent.WithModel(model, opts...)` (a handle stays a handle to its deployment) |
| `Agent.local_runtime` | `agent.OnRuntime(*agents.LocalRuntime)` / `agents.WithRuntime(runtime)` |
| `Agent.load_from(agent_name=, agent_id=, server_url=, api_key=, client=)` | `agents.LoadFrom(agents.LoadFromOptions{...})` (import `agents/remote` to register the transport); `agent.Remote()` is the deployment |
| `Agent.load_session(session_id, server_url=, api_key=, client=)` (deprecated) | `agents.LoadSession(ctx, sessionID, serverURL, apiKey, client, opts...)` (`Deprecated:`; use `LoadFrom(...).Session(id)`) |
| `remote_transport.upload_file(deployment, source, name=, media_type=)` | `agent.UploadFile(ctx, source, agents.UploadOptions{...})` on a loaded agent |
| `AgentSettings` | `agents.AgentSettings` (unknown fields refused, as `extra="forbid"`) |
| `AgentSettingsPatch` | `agents.AgentSettingsPatch` |
| `SessionAgentSettingsPatch` | `agents.SessionAgentSettingsPatch` |
| `SessionAgentCustomization` | `agents.SessionAgentCustomization` |
| `session_refused_settings(data)` | `agents.SessionRefusedSettings(json)` |
| `keyed_instructions: dict[str, str]` (ordered) | `agents.KeyedInstructions` (`[]agents.KeyedInstruction`, JSON keys in order) |
| `SandboxSettings` | `agents.SandboxSettings` (interface) + `agents.DecodeSandboxSettings` |
| `SandboxSettingsPatch` | `agents.SandboxSettingsPatch` |
| `SessionSandboxSettingsPatch` | `agents.SessionSandboxSettingsPatch` |
| `NoSandboxSettings` | `*agents.NoSandboxSettings` |
| `BashkitSandboxSettings` | `*agents.BashkitSandboxSettings` |
| `MistralSandboxSettings` | `*agents.MistralSandboxSettings` |
| `UnknownSandboxSettings` | `*agents.UnknownSandboxSettings` |
| `BuiltinsSettingsPatch` | `agents.BuiltinsSettingsPatch` |
| `ConnectorSettings` | `*agents.ConnectorSettings` |
| `AllConnectorsSettings` | `*agents.AllConnectorsSettings` |
| `UnknownConnectorSettings` | `*agents.UnknownConnectorSettings` |
| `LocalSkillBundleSettings` | `*agents.LocalSkillBundleSettings` |
| `RegistrySkillSettings` | `*agents.RegistrySkillSettings` |
| `AllRegistrySkillsSettings` | `*agents.AllRegistrySkillsSettings` |
| `UnknownSkillSettings` | `*agents.UnknownSkillSettings` |
| `RemoteMCPSettings` | `agents.RemoteMCPSettings` |
| `HeaderBindingSettings` | `*agents.HeaderBindingSettings` |
| `SandboxHeaderBindingSettings` | `agents.SandboxHeaderBindingSettings` (interface) + `agents.DecodeHeaderBindingSettings` |
| `SessionHeaderBindingSettings` | `agents.SessionHeaderBindingSettings` (alias of the interface; `*HeaderBindingSettings` refused in a Session) |
| `UnknownHeaderBindingSettings` | `*agents.UnknownHeaderBindingSettings` |
| `SessionGitProviderIntegration` | `*agents.SessionGitProviderIntegration` |
| `SessionGitResource` | `agents.SessionGitResource` |
| `SessionMistralApiBinding` | `*agents.SessionMistralApiBinding` |
| `SessionWorkspaceHeaderBindings` | `*agents.SessionWorkspaceHeaderBindings` |
| `Builtins` | `agents.Builtins` (+ `agents.BuiltinsNone()`) |
| `ProgrammaticToolCallingConfig` | `agents.ProgrammaticToolCallingConfig` (+ `agents.ProgrammaticToolCalling` switch) |
| `BashTimeout` | `agents.BashTimeout` |
| `PermissionMode` | `agents.PermissionMode` |
| `PermissionPolicy` | `agents.PermissionPolicy` |
| `PermissionRule` | `agents.PermissionRule` |
| `Subagent` | `*agents.Subagent`, built with `agents.NewSubagent(name, description, instructions, agents.SubagentOptions{...})` |
| `SubagentPolicy` | `agents.SubagentPolicy` (+ `agents.DefaultSubagentPolicy()`, `agents.WithIdleStarts`) |

## Tools

| Python | Go |
|--------|----|
| `tool` (decorator) | `agents.NewTool[In, Out](name, fn, opts...)`, `agents.NewToolWithContext[In, Out](...)` |
| `PythonTool` | `*agents.FuncTool` |
| `client_tool` (decorator) | `agents.NewClientTool[In, Out](name, opts...)` |
| `ClientTool` | `*agents.ClientTool[In, Out]` (`Called`, `Arguments`, `Answer`, `AnswerAny`) |
| `ClientToolAnswer` | `agents.ClientToolAnswer` (from `ClientTool.Answer`) |
| `ClientToolAnswers` | `*agents.ClientToolAnswers` (`agents.NewClientToolAnswers(default, answers...)`) |
| `ClientToolCall` | `agents.ClientToolCall` |
| `ToolDefinition` | `agents.ToolDefinition` |
| `ToolAnnotations` | `agents.ToolAnnotations` (+ `agents.DefaultToolAnnotations()`) |
| `ToolModelAccess` | `agents.ToolModelAccess` |
| `ToolResult` | `agents.ToolResult` (+ `agents.ToolResultError`) |
| `ToolError` | `*agents.ToolError` (+ `agents.FailedToolResult`) |
| `ToolCall` | `agents.ToolCall` |
| `ToolCallbackContext` | `*agents.ToolCallbackContext` |
| `Depends` | `agents.Depends[T]()` with `agents.ToolDepends(...)`; read with `agents.SessionInputValue[T](ctx, ...)` |
| `SessionInput` | `agents.SessionInput` (interface: `InputID() string`) |
| `State` | `agents.State` (`NewState`, `DecodeState`, `DecodeSavedState`, `Type`, `StateJSON`, `Keys`, `Value`, `Decode`, `SandboxPolicy`, `Equal`, `JSON`), written byte for byte as Python's `model_dump_json` |
| `sandbox_policy.SandboxPolicy` | `agents.SandboxPolicy{Network, HeaderBindings, SecretOrigins}` |
| `assembly.stateful.StateMap`, `StatefulRow.call`, `SavedStateTooLargeError`, `MAX_VALUE_BYTES`, `MAX_TOTAL_BYTES` | `agents.StateMap` (`NewStateMap`, `Get`, `Set`, `Values`, `Call`), `agents.SavedStateTooLargeError`, `agents.MaxSavedValueBytes`, `agents.MaxSavedTotalBytes` |

## Hooks and callbacks

| Python | Go |
|--------|----|
| `Hook` | `*agents.Hook` (one function field per hook point) |
| `hook` (namespace of request/result types) | `agents.PreAgentTurn`, `PostAgentTurn`, `PreLlmCall`, `PostLlmCall`, `PreToolCall`, `PostToolCall`, `ReplaceAssistantContent`, and the `agents.HookResult` members `PreAgentTurnContinue`, `PreAgentTurnSkip`, `PreLlmCallContinue`, `PreLlmCallSkip`, `PostLlmCallAccept`, `PostLlmCallRetry`, `PostLlmCallReject`, `PostAgentTurnAccept`, `PostAgentTurnRetry`, `PostAgentTurnReject`, `PreToolCallContinue`, `PreToolCallSkip`, `PostToolCallContinue` |
| `HookDecision` | `agents.HookDecision` |
| `skip` / `retry` / `reject` | `agents.Skip` / `agents.Retry` / `agents.Reject` |
| `HookCallbackContext` | `*agents.HookCallbackContext` |
| `CallbackContext` | `*agents.CallbackContext` |
| `CallbackSession` | `agents.CallbackSession` |
| `SandboxHook` | `agents.SandboxHook` (interface) + `agents.SandboxHookFuncs` |
| `SandboxCallbackContext` | `*agents.SandboxCallbackContext` |
| `SandboxExecutionResult` | `agents.SandboxExecutionResult` |
| `KeepCallbackOpen` | `agents.KeepCallbackOpen` |

## Sandboxes, network, connectors, skills, secrets

| Python | Go |
|--------|----|
| `Sandbox` | `agents.Sandbox` (interface) |
| `NoSandbox` | `*agents.NoSandbox` (`agents.NewNoSandbox`) |
| `MistralSandbox` | `*agents.MistralSandbox` (`agents.NewMistralSandbox(agents.MistralSandboxOptions{...})`) |
| `LocalDockerSandbox` | `*agents.LocalDockerSandbox` (`agents.NewLocalDockerSandbox`) |
| `DangerousLocalSandbox` | `*agents.DangerousLocalSandbox` (`agents.NewDangerousLocalSandbox`) |
| `BashkitSandbox` | `*agents.BashkitSandbox` (`agents.NewBashkitSandbox`) |
| `Network` | `agents.Network` (`agents.NoNetwork()`, `agents.AllNetwork()`, `agents.AllowNetwork(hosts...)`) |
| `EgressPolicy` | `agents.EgressPolicy` (`agents.EgressBlockAllPolicy()`, `EgressAllowAllPolicy()`, `EgressCustomPolicy(cidrs...)`) |
| `HeaderBinding` | `agents.HeaderBinding` |
| `GitHubBinding` | `agents.GitHubBinding` |
| `MistralApiBinding` | `agents.MistralApiBinding` |
| `WorkspaceHeaderBindings` | `agents.WorkspaceHeaderBindings` |
| `Connector` | `*agents.Connector` |
| `connector` | `agents.NewConnector(name, opts...)` |
| `AllConnectors` | `*agents.AllConnectors` |
| `all_connectors` | `agents.NewAllConnectors(opts...)` |
| `RemoteMCP` | `*agents.RemoteMCP` (`agents.NewRemoteMCP(url, agents.RemoteMCPOptions{...})`) |
| `LocalSkillBundle` | `*agents.LocalSkillBundle` (`agents.LocalSkillBundleFromDirectory`) |
| `LocalSkillFile` | `agents.LocalSkillFile` |
| `RegistrySkill` | `*agents.RegistrySkill` |
| `AllRegistrySkills` | `*agents.AllRegistrySkills` |
| `all_registry_skills` | `agents.NewAllRegistrySkills()` |
| `SandboxWorkspaceSkills` | `*agents.SandboxWorkspaceSkills` (`agents.NewSandboxWorkspaceSkills`) |
| `MistralSecret` | `agents.MistralSecret` (`agents.WorkspaceSecret(name, workerEnv)`) |
| `experimental.BlokhusSandbox` | `*agents.BlokhusSandbox` (`agents.NewBlokhusSandbox`), re-exported as `experimental.BlokhusSandbox` |
| `experimental.BlokhusVolume` | `agents.BlokhusVolume`, re-exported as `experimental.BlokhusVolume` |
| `experimental.SocketSandbox` | `*agents.SocketSandbox` (`agents.NewSocketSandbox`), re-exported as `experimental.SocketSandbox` |
| `experimental.CustomSandbox` (+ `CustomSandboxExecuteRequest/Result`, `CustomSandboxReadFileRequest/Result`, `CustomSandboxWriteFilesRequest/Result`) | `experimental.CustomSandbox`, `NewCustomSandbox(newProvider, opts)`, `CustomSandboxProvider` (+ optional `Deleter`, `Files`, `SessionHooks`) and the same-named request/result types |
| `experimental.SandboxPreparationFailedError` | `*agents.SandboxPreparationFailedError` (`agents.NewSandboxPreparationFailedError(message, code)`; `Code` is an `agents.GitProviderFailureCode`) |
| `experimental.resolve_file_source` | `experimental.ResolveFileSource` |
| `experimental.sandbox_exists` | `experimental.SandboxExists` (+ `ErrSandboxFileNotFound`) |

### The sandbox runtime (`internal/sandbox`, Python `vibe_agents.sdk.sandbox` and the harness sandbox port)

| Python | Go |
|--------|----|
| `SandboxDriver` / `SandboxPort` | `sandbox.Runtime` (start/stop, `Execute`, `ReadFile`, `WriteFiles`), `sandbox.BackgroundProcesses`, `sandbox.Pauser`, `sandbox.Checkpointer`, `sandbox.FileHolder`, `sandbox.NativeFileTools` |
| `SandboxResource` (provision, hooks, replace on loss) | `sandbox.Manager` (`NewManager(factory, hooks)`): provisions on first use, runs the hooks, replaces a lost sandbox |
| `contracts.SandboxHook` / `HookSandbox` / `SandboxCallbackContext` | `agents.SandboxHook` (adapted to `sandbox.Hook`), `sandbox.HookSandbox` behind `agents.HookSandbox` |
| `LocalHostSandboxDriver` (`DangerousLocalSandbox`) | `internal/sandbox/localhost` |
| `LocalDockerSandboxDriver` (Docker Engine API on the Unix socket) | `internal/sandbox/localdocker` |
| `BashkitSandboxDriver` (virtual bash, `mvdan.cc/sh/v3`) | `internal/sandbox/bashkit` |
| `koyeb.py` `KoyebSandboxDriver` (`MistralSandbox`) | `internal/sandbox/mistral` |
| `koyeb_proxy.py`, `proxy_lifecycle.py`, `proxy_integrations.py`, `proxy_environment.py`, `proxy_env_file.py` | `sandbox.ProxyResource`, `sandbox.ProxyLifecycle`, `sandbox.ProxyIntegration`, `sandbox.WithProxyEnvironment`, `sandbox.WriteEnvFileCommand` |
| `bootstrap.py` | `sandbox.BootstrapClient` |
| `blokhus.py`, `blokhus_volumes.py` (experimental) | `internal/sandbox/blokhus` |
| `socket.py` `SocketSandbox` (experimental) | `internal/sandbox/socket` |
| `file_materialization.py` | `sandbox.FileMaterializer` |
| `file_upload.py` | `sandbox.UploadParts`, `sandbox.ExtractFilesCommand` |
| `file_names.py`, `paths.py` | `sandbox.NormalizedRelativePath`, `sandbox.NormalizedRoot`, `sandbox.PathsOverlap`, `sandbox.ManagedFilesRoot` |
| `instance_types.py` | `sandbox.InstanceTypes`, `sandbox.WithRuntimeMemoryLimits` |
| `refusal.py` | `sandbox.RefusedError`, `sandbox.IsRefusal`, `sandbox.CreateFailureReason` |
| `metrics.py` `SandboxMetrics` | `sandbox.Metrics` (`RecordSandboxCreate`, `RecordSandboxExec`) |
| `metrics.KoyebSandboxMetrics`, `runtime_metrics.WorkerKoyebSandboxMetrics` | `internal/sandbox/mistral/metrics.go` (`KoyebMetrics`, `OTelKoyebMetrics`, `SetKoyebMetrics`): the 9 instruments of Python |
| `KoyebSandboxRuntimeSettings()` | `mistral.SettingsFromEnv` (the same variables, older names included) |
| `assembly/workspace_skills.py` `find_workspace_skills` | `sandbox.FindWorkspaceSkills` |
| `assembly/sandbox_skills.py` `SandboxSkillFiles` | `sandbox.SkillFiles` (`Provision`, `Rewrite`); the skill catalog (frontmatter parsing) is the skills layer's |
| `koyeb_service_pools.py` | `internal/sandbox/mistral/service_pools.go` (`ServicePoolName`, `SyncServicePools`, `ReadClaim`), on koyeb-sdk 1.7.0's API |
| `koyeb_secrets.py` | the per-process secret cache of `internal/sandbox/mistral` |

## Approvals and sign-ins

| Python | Go |
|--------|----|
| `AllowApproval` | `agents.AllowApproval` |
| `DenyApproval` | `agents.DenyApproval` |
| `ApprovalRequest` | `agents.ApprovalRequest` |
| `ApprovalTool` | `agents.ApprovalTool` |
| `ApprovalHandler` | `agents.ApprovalHandler` (func type) |
| `ApprovalCallbackContext` | `*agents.ApprovalCallbackContext` |
| `SignInRequest` | `agents.SignInRequest` |
| `SignInAnswer` | `agents.SignInAnswer` (`agents.NewSignInAnswer`) |

## Records, events, entries, content

| Python | Go |
|--------|----|
| `TurnState` | `agents.TurnState` (interface) + `agents.DecodeTurnState` |
| `Running` / `Blocked` / `Interrupted` / `Failed` | `agents.Running` / `agents.Blocked` / `agents.Interrupted` / `agents.Failed` |
| `Completed` | `agents.Completed` (output as JSON) + `agents.CompletedOutput[T]` |
| `UnknownOutcome` | `agents.UnknownOutcome` |
| `InvalidOutput` | `agents.InvalidOutput` (`Completed.InvalidOutput`) |
| `OpenCallback` | `agents.OpenCallback` (interface) + `agents.DecodeOpenCallback` |
| `OpenApproval` / `OpenSignIn` / `OpenClientToolCall` / `UnknownOpenCallback` | same names |
| `Busy` / `TurnConflict` | `agents.Busy` / `agents.TurnConflict` |
| `Answered` / `AlreadySettled` / `NotFound` | same names (`agents.AnswerOutcome` interface) |
| `Termination` | `agents.Termination` (interface) + `agents.DecodeTermination` |
| `CompletedTermination` / `CancelledTermination` / `FailedTermination` / `UnknownTermination` | same names |
| `SessionInfo` | `agents.SessionInfo` |
| `TokenUsage` | `agents.TokenUsage` |
| `ProtocolError` | `agents.ProtocolError` |
| `UnknownValue` | `agents.UnknownValue` (open string enums keep unknown values in their own type) |
| `Event` | `agents.Event` (interface) + `agents.DecodeEvent` |
| `TurnStarted`, `TurnEnded`, `CallbackOpened`, `CallbackResolved`, `Notice`, `EntryAdded`, `EntryCompleted`, `TextDelta`, `ToolCallArgumentsDelta`, `TurnUpdated`, `SessionUpdated`, `UnknownEvent` | same names |
| `MessageEntry` / `ContextMessage` / `ToolCallEntry` / `ToolResultEntry` / `UnknownEntry` | same names (`agents.Entry` interface + `agents.DecodeEntry`) |
| `TextContentBlock`, `ImageContentBlock`, `AudioContentBlock`, `ResourceLinkContentBlock`, `EmbeddedResourceContentBlock`, `UnknownContentBlock` | same names (`agents.ContentBlock` interface + `agents.DecodeContentBlock`, `agents.ContentBlocks`) |
| `ContentAnnotations` | `agents.ContentAnnotations` |
| `HistoryImportEntry` | `agents.HistoryImportEntry` (interface) + `agents.DecodeHistoryImportEntry` |
| `HistoryImportMessage` / `HistoryImportReasoning` / `HistoryImportSnapshot` / `HistoryImportToolCall` / `HistoryImportToolResult` | same names |

## Errors

All errors match `errors.Is(err, agents.ErrAgents)`; each embeds its Python parent class so `errors.As` matches parents.

| Python | Go |
|--------|----|
| `AgentsError` | `*agents.AgentsError`, sentinel `agents.ErrAgents` |
| `SdkError` | `*agents.SdkError`, sentinel `agents.ErrSdk` |
| `InvalidCursorError` | `*agents.InvalidCursorError` (embeds `SdkError`) |
| `UnsupportedAgentFeatureError` | `*agents.UnsupportedAgentFeatureError` (embeds `SdkError`), sentinel `agents.ErrUnsupportedAgentFeature` |
| `LegacySessionError` | `*agents.LegacySessionError` (embeds `UnsupportedAgentFeatureError`) |
| `SessionNotFoundError` | `*agents.SessionNotFoundError` |
| `SessionBusyError` | `*agents.SessionBusyError` |
| `SessionIdempotencyConflictError` | `*agents.SessionIdempotencyConflictError` |
| `SessionMessageRejectedError` | `*agents.SessionMessageRejectedError` |
| `SessionInstructionsRejectedError` | `*agents.SessionInstructionsRejectedError` |
| `SessionTerminatedError` | `*agents.SessionTerminatedError` |
| `UnsupportedSessionProcedureError` | `*agents.UnsupportedSessionProcedureError` |
| `MistralConnectorNotFoundError` | `*agents.MistralConnectorNotFoundError` |
| `SessionInUseError` | `*agents.SessionInUseError` |
| `SessionConfigMismatchError` | `*agents.SessionConfigMismatchError` |
| `TurnNotFoundError` | `*agents.TurnNotFoundError` |
| `ClientToolAnswerError` | `*agents.ClientToolAnswerError` |
| `RemoteAgentDeploymentNotFoundError` | `*agents.RemoteAgentDeploymentNotFoundError` |
| `OutcomeUnknownError` | `*agents.OutcomeUnknownError`, sentinel `agents.ErrOutcomeUnknown` |
| `SessionStartupTimeoutError` | `*agents.SessionStartupTimeoutError` (embeds `OutcomeUnknownError`) |
| `ObservationLost` | `*agents.ObservationLost`, sentinel `agents.ErrObservationLost` |
| `RemoteStreamLostError` | `*agents.RemoteStreamLostError` (embeds `ObservationLost`; `Reason`) |
| `RemoteSessionConflictError` | `*agents.RemoteSessionConflictError` |
| `RemoteSessionTurnConflictError` | `*agents.RemoteSessionTurnConflictError` (embeds `RemoteSessionConflictError`; `ExpectedTurnID`) |
| `RemoteSessionStartFailedError` | `*agents.RemoteSessionStartFailedError` |
| `SessionCallbackSettledError` / `SessionCallbackRejectedError` / `SessionCommandRejectedError` | same names |
| `SessionTurnActiveError` | `*agents.SessionTurnActiveError` (embeds `SessionBusyError`; `ActiveTurnID`) |
| `SourcesLeftOutError` | `*agents.SourcesLeftOutError` (embeds `SdkError`) |
| `APIStatusError` | `*agents.APIStatusError`, sentinel `agents.ErrAPIStatus`; `agents.NewAPIStatusError` picks the subclass |
| `AuthenticationError` / `PermissionDeniedError` / `RateLimitError` / `InternalServerError` | same names (embed `APIStatusError`) |
| `APIConnectionError` | `*agents.APIConnectionError`, sentinel `agents.ErrAPIConnection` |
| `APITimeoutError` | `*agents.APITimeoutError` (embeds `APIConnectionError`) |
| `SandboxPreparationFailedError` (experimental) | `*agents.SandboxPreparationFailedError` (embeds `AgentsError`; `Code`) |
| `ExperimentalWarning` | `agents.ExperimentalWarning` (slog category; `AGENTS_SDK_EXPERIMENTAL_WARNINGS=0` hides it) |
| (not exported in Python `__all__`, ported for completeness) `FileUploadError`, `SessionEncryptionMismatchError`, `SessionEncryptionRequiredError`, `SessionDecryptionError` | same names |

## Determinism

| Python | Go |
|--------|----|
| `now` | `agents.Now(ctx)` |
| `uuid4` | `agents.UUID4(ctx)` |
| `random` | `agents.Random(ctx)` |
| `sleep` | `agents.Sleep(ctx, d)` |
| (workflow binding) | `agents.WithDeterminism(ctx, agents.Determinism)` |

## Runtime

| Python | Go |
|--------|----|
| `Client(api_key=, server_url=, agents_url=, content_encryption_key=, content_encryption_previous_key=)` | `*agents.Client` (`agents.NewClient(agents.ClientOptions{...})`); `ClientOptions.Runtime` makes it a local client |
| `Client.list_sessions(scope=, root=, parent=, status=, limit=)` | `client.ListSessions(ctx, agents.ListSessionsParams{...})`, `client.Sessions(ctx, params)` (`iter.Seq2`) |
| `Client.close()` | `client.Close()` |
| (a client's session by ID) | `client.Session(id, opts...)`, `client.CreateSession(ctx, agentID, agentName, opts...)` |
| `Session` | `*agents.Session`: `ID`, `Turn`, `SendMessage`, `StartTurn`, `Run`, `UpsertInstructions`, `DeleteInstructions`, `Events` (`iter.Seq2`), `Cancel`, `Subagents`, `Info`, `History`, `UploadFile` |
| `Turn` | `*agents.Turn`: `ID`, `Started`, `Get`, `Result`, `Events`, `Steer`, `Answer`, `Interrupt` |
| `Session.iter_events(after=)`, `Turn.result(after=)` | `agents.After(cursor)` / `agents.AfterState(state)` |
| `list_sessions(host="local")` | `agents.ListSessions(ctx, agents.ListSessionsParams{...})` |
| `list_sessions(host="deployed", client=)` | `agents.ListSessionsOn(ctx, params, "deployed", client)` (`"local"` for the local runtime) |
| `local_runtime` | `agents.NewLocalRuntime(agents.LocalRuntimeOptions{...})`, `agents.DefaultLocalRuntime()` |
| `LocalRuntime` | `*agents.LocalRuntime` (`ListSessions`, `ProgramTimeoutSeconds`, `Close`) |
| `local_runtime(journal_factory=JsonFileSessionJournal.in_directory(d))` | `LocalRuntimeOptions{JournalDir: d}` (or `Journals:` an `agents.JournalFactory` of `agents.Journal`) |
| `local_runtime(event_log_directory=)` | `LocalRuntimeOptions{EventLogDir: ...}` |
| `Session.upload_file` (local embedding) | `session.UploadFile(ctx, source, agents.UploadOptions{...})`, `agents.EmbedFile` |
| `upload_file` (deployed agents) | `agent.UploadFile(ctx, source, agents.UploadOptions{...})` on a loaded agent; `internal/transport/remote.Transport.UploadFile` |
| (transport seam) | `agents.Transport`: `agents/local_transport.go` in-process, `internal/transport/remote.Transport` for deployed agents (`agents/remote` registers it) |
| `transport.remote.ContentKey(key, previous_key)` | `remote.NewContentKey(main, previous)` (`internal/transport/remote`); `agents.ClientOptions.ContentEncryptionKey` |
| `transport.socket.SocketSessionTransport`, `unix_jsonrpc` | `internal/transport/socket` (`Call`, `WaitUntilServed`, `WireErrorName`), `internal/transport/unixjsonrpc` (`Call`, `Listen`, `Serve`) |
| `transport.strict_sources` (`AGENTS_SDK_STRICT_SOURCES`) | `remote.StrictSources()`; a start enforces it |
| `transport.annotation_keys`, `completion_attribution` | `internal/sessionworkflow` (`HarnessTurnIDAnnotation`, `CompletionAttributionOf`) |
| `experimental.channels` (module) | `agents/experimental/channels`: `Channels` (`channels.New(inbounds, outbounds)`), `Webhook`, `Subscription`, `InboundEvent`, `InboundContext`, `InboundState`, `Inbound` (interface) + `InboundBase` (embed it, `Bind` it in the constructor), `Outbound` (interface) + `OutboundBase`, `Interactive`, `CallbackCard`, `CallbackEvent`, `OutboundContext`, `OutboundState`, `Key` (`channels.KeyOf`), `Per` (`channels.Per(key, create)`), `NewSession` (`channels.NewSessionRule()`), `ThisSession` (`channels.ThisSessionRule()`), `Literal`, `ClassPath`, `WorkerForm`, `Rebuild`, `OutboundClassPath`, `OutboundWorkerForm`, `RebuildOutbound`, `CheckOutboundList`, `SessionOutboundID`, `InboundID`, `SessionInboundID`, `RegisterInbound`, `RegisterOutbound`, `FreezeRegistry`, `UntrustedContext` |
| `experimental.channels.ChannelError`, `InboundError`, `OutboundError`, `ChannelErrorCode` | same names (`channels.NewInboundError(code, message, inboundID)`, `NewOutboundError(code, message, outboundID)`); the codes are `channels.Code*` constants; `errors.As` matches `**ChannelError`, `*agents.ToolError` and `agents.ErrAgents` |
| `experimental.channels.fixtures.WebhookEvent`, `fixtures.webhook` | `channels.WebhookEvent`, `channels.WebhookFixture(body, webhook, opts...)` (+ `WithProvider`, `WithEventType`, `WithDedupKey`) |
| `experimental.channels.slack` (inbounds, events, keys, fixtures) | `agents/experimental/channels/slack`: `NewMentions`, `NewDirectMessages`, `NewMessages`, `NewChannelMessages`, `NewSlashCommands`, `NewReactions` (each with `WithHandler` for an override), the `MessageEvent` / `SlashCommand` / `Reaction` typed events, `ThreadKey` / `ChannelKey` / `UserKey`, the `*Match` constants, and the fixtures `MentionFixture`, `DirectMessageFixture`, `ChannelMessageFixture`, `MessageFixture`, `SlashCommandFixture`, `ReactionFixture` (`FixtureOptions`) |
| `experimental.channels.github` (inbounds, events, keys, marker, fixtures) | `agents/experimental/channels/github`: `NewPullRequests`, `NewPullRequestComments`, `NewIssues`, `PullRequestEvent` / `PullRequestCommentEvent` / `IssueEvent` (+ `*FromEvent`), `PRKey`, `IssueKey`, `AgentMarker`, `MarkerInstruction`, `NotMarked`, `PushesPerHour`, the prompts (`PullRequestPrompt`, `PullRequestCommentPrompt`, `IssuePrompt`, `GitHubContext`), and the fixtures `PullRequestFixture`, `PullRequestCommentFixture`, `IssueFixture` |
| `experimental.channels.testing.Hub`, `hub(agent)`, `Delivery`, `DeliveryOutcome` | `agents/experimental/channels/testing`: `NewHub(agent, declared)`, `hub.Deliver(ctx, event)`, `hub.StartSession(ctx, declared)`, `hub.Session(id)`, `hub.Inbounds(id)`, `hub.Close()`; `Delivery`, `DeliveryOutcome` and the `Started` ... `InboundRemoved` outcomes |
| `channel_routing` (`decode_body`, `filterable_body`, `inbound_fires`, `matching_inbounds`, `routing_key`, `decide`, `route`) | `channels.DecodeBody`, `FilterableBody`, `InboundFires`, `MatchingInbounds`, `RoutingKey` (returns `*InvalidRoutingKey`), `Decide`, `RouteOf`; `RouteState` and `RouteDecision` with their values |
| `channels.handling` (`run_inbound_handler`, `InboundOutcome`, `InboundHandlerError`), `channels_local` (`run_handler`, `admit`, `apply`, `too_large`) | `internal/channels`: `RunInboundHandler`, `RunInboundHandlerOnEvent`, `RunHandler`, `Admit`, `Apply`, `TooLarge`, `InboundOutcome`, `InboundHandlerError` |
| `channels.session_inbounds`, `session_outbounds`, `sender_scope` (`ctx.session.channels`) | `internal/channels`: `SessionChannelsOf(sessionID)` (`Inbounds.Add/List/Remove`, `Outbounds.Add/List/Remove/Set`), `WithSessionInboundSender` / `WithSessionOutboundSender` bind a sender in the context a tool or hook runs with |
| (outbound runtime: the session workflow's outbound activities) | `internal/channels.OutboundSet` (`Dispatch`, `Answer`, `SetCallbackOutcome`, `Notices`); the outbounds `slack.NewThread` and `github.NewComments` post over `SlackAPI` / `GitHubAPI` (fakeable; `HTTPSlackAPI` / `HTTPGitHubAPI` over net/http) |
| (agents serve webhook endpoint; Python has none, Triggers owns it) | `internal/channels.WebhookHandler` (`Hub`, `Verifiers`, `Providers`), `SlackSignatureVerifier`, `GitHubSignatureVerifier`, `TriggersHeaders` |
| `experimental.session_protocol.attach(session)` | `experimental.Attach(session)` (`agents/experimental`): `Info`, `ReadSession`, `ListHistory`, `ListTurns`, `Rename`, `Archive`, `AnswerCallback`, `AnswerApproval`, `UploadFile`, `Events`, `LastEventID`, `Close` |
| `testing.ScriptedModel`, `testing.call`, `testing.reply`, `testing.run_typescript` | `testing.NewScriptedModel(...)`, `testing.Call`, `testing.Reply`, `testing.RunTypescript` (+ `testing.Fail`, `testing.ReplyWithUsage(text, testing.Usage{...})`, `AssertConsumed`, `Transcript`, `ToolNames`) |
| `pattern` | `agents/pattern` (`tool`, `connector`, `hook`, `sandboxhook`) |
| `mistralai.agents.experimental` (sandboxes) | `agents/experimental` (`BlokhusSandbox`, `BlokhusVolume`, `SocketSandbox`); the other experimental names come with their phase |
| `redaction` (module) | `agents/redaction` |
| `pattern.tool.web_fetch` | `patternTool.WebFetch()` |
| `pattern.tool.web_search` | `patternTool.WebSearch(opts...)` (+ `WebSearchBaseURL`, Go only, for a fake service) |
| `pattern.connector.WebSearch` | `patternConnector.WebSearch()` |
| `pattern.sandbox_hook.GitIdentity(name=, email=)` | `patternSandboxHook.NewGitIdentity(name, email)` |
| `pattern.hook.StructuredOutputHook[T]` | `patternHook.NewStructuredOutputHook[T](opts)`; give `hook.Hook` to `agents.WithHooks` |
| `experimental.pattern.tool.generate_image`, `edit_image` | `experimentalTool.GenerateImage(opts...)`, `EditImage(opts...)` (+ `ImageToolClient(experimentalTool.ClientOptions{...})`, Go only) |
| `experimental.pattern.tool.analyze_image`, `ocr_document` | `experimentalTool.AnalyzeImage(opts...)`, `OCRDocument(opts...)` (+ `FileAnalysisClient(experimentalTool.ClientOptions{...})`, Go only) |
| `experimental.pattern.tool.analyze_image_tool(model, with_ocr_document=)`, `ocr_document_tool(model)` | `experimentalTool.AnalyzeImageTool(model, withOCRDocument, opts...)`, `OCRDocumentTool(model, opts...)` |
| `experimental.pattern.connector.UnifiedSearch` | `experimentalConnector.UnifiedSearch()` |
| `redaction.RegexRedactionPolicy`, `AttributeRedactionPolicy`, `CallbackRedactionPolicy` | same names in `agents/redaction` (`NewRegexRedactionPolicy`, `NewCallbackRedactionPolicy`); `redaction.Policies(...)`, `redaction.WithRedaction(...)` |
| `redaction.DEFAULT_*`, `EMAIL_PATTERN`, `IPV4_PATTERN`, `CARD_NUMBER_PATTERN` | `redaction.Default*`, `redaction.EmailPattern`, `IPv4Pattern`, `CardNumberPattern` |
| `run_typescript` (programmatic tool calling) | built in: a tool with the default `agents.ToolAccessProgrammatic` is called from `run_typescript` as `tools.<namespace>.<name>`; `agents.Builtins{ProgrammaticToolCalling: agents.ProgrammaticToolCallingOff()}` turns it off; `agents.WithProgramTimeout(seconds)` and `LocalRuntimeOptions.ProgramTimeoutSeconds` bound each program |

## Harness internals (`internal/harness`, `internal/sources`)

The Python harness (`mistralai-vibe-harness` 0.1.35) is closed; these rows name the Go code that reproduces it.
`parity/` checks them against the Python package itself (`parity/README.md`).

| Python | Go |
|--------|----|
| harness prompts (system prompt, `<Context>` notes, compaction view) | `internal/harness/prompts.go`, `loop.go` (`systemPrompt`, `view`, `withContexts`) |
| `runtime.completion.request._show_context`, `_wrap_context`, `_escape_context_end_tag` | `loop.go` `view` / `withContexts`, `sources.go` `contextEndTag` |
| `runtime.completion.providers.stream_normalization.model_tool_call_id` | `harness.ModelToolCallID` |
| `app_server.session.local_record` transient events | harness `Event.droppedBefore` / `session.dropArgumentDeltas` |
| `vibe_agents.sdk.client.events.follow` (turn ownership) | `agents/waits.go` `turnEvents` |
| `vibe_agents.sdk.transport.telemetry.LocalSessionTelemetry` | `agents/session_telemetry.go` |
| harness `agent_tools` (`tools.agents.*` spawn/send_message/interrupt/list/list_configs, `wait`, messaging guidance) | `internal/harness/subagents.go` (schemas in `subagent_schemas.json`, argument checks in `arguments.go` in the harness core's order), `prompts.go` |
| `run_typescript` replayable sandbox (pause and replay, durable time and randomness, budgets, `tools.self.sleep`, `step()`) | `internal/harness/program_runtime.go`, `program_scheduler.go`, `program_calls.go`, `program_engine.go`: the harness's own runtime JS on goja, checked against 35 oracle programs (`internal/harness/tests/testdata/programs`) |
| the program projection (a program's calls shown as tool entries, `main()`'s value read by the model) | `program_calls.go` `programCallRecord`, `recordRefused`; `programCallKind` entries |
| `search_tool_functions` (harness core discovery) | `internal/harness/search.go`: the same answers byte for byte; a search is a `Notice` (level info, "Searched for relevant tools"), not ToolCall/ToolResult entries |
| `capabilities.plugins.mcp`, `hosts/mcp_http.py` | `internal/sources/mcp.go` (official MCP Go SDK) |
| `capabilities.plugins.mistral_connectors`, `sdk/assembly/connectors.py` | `internal/sources/connectors.go`, `signin.go` |
| `capabilities/skills.py`, `sdk/assembly/{sandbox_skills,skill_files,registry_skills,workspace_skills}.py` | `internal/sources/skills.go` |
| `runtime/session/notices.py` | `internal/sources/notices.go` |
| `sdk/transport/strict_sources.py` (local) | `internal/sources/strict.go`, `agents/assembly_sources.go` |
| `SkillProvisioningError` | `agents.SkillProvisioningError` |
| harness `app_server/subagents/list`, `app_server/catalog/list` | `app.SubagentsListMethod`, `app.CatalogListMethod`, served by `agents app-server` and read by the socket transport's `Subagents` and `ListSessions` (Python's app server answers -32601 for both) |

## The app layer and the CLI (`internal/app`, `cmd/agents`)

Python `vibe_agents.sdk.app` and `mistralai.agents._cli*` become `internal/app/...` (the operations) and
`cmd/agents` (the cobra commands that render them). A Go project exposes its agent to the CLI with
`agents.Serve(ctx, agent)` (import `agents/serve` for its side effect): the CLI builds the project's binary and
runs it in the `describe` mode to read what the agent declares (`agents.Describe`), as Python imports `main:agent`.

| Python | Go |
|--------|----|
| `loader.load_app(root)` → `AgentApp` | `app.LoadApp(ctx, root)` or `(&app.Loader{...}).Load(ctx, root)` → `*app.AgentApp` (`Name`, `Description`, `Binary`, `Root`) |
| `loader.declared_session_input_schemas`, `declared_subagent_policy` | read off `agents.Description.Deploy` (`agents.DeployConfiguration`) |
| `info.render(loaded, errors=, warnings=)` | `app.RenderInfo(loaded, issues, warnings)` |
| `preflight.load_worker_app(path)` | `app.LoadWorkerApp(ctx, env, path, loader)`; `app.PreflightError{Issues}` |
| `preflight.sandbox_dependency_issues`, `worker_sandbox_issues`, `mcp_credential_issues` | `app.SandboxDependencyIssues`, `app.WorkerSandboxIssues`, `app.MCPCredentialIssues` |
| `config.mistral_api_url`, `mistral_api_root`, `is_public_mistral_api`, `other_install_api_root`, `is_managed_worker` | `app.MistralAPIURL`, `app.MistralAPIRoot`, `app.IsPublicMistralAPI`, `app.OtherInstallAPIRoot`, `app.IsManagedWorker` (each takes an `app.Env`, nil for the process's) |
| `config.load_control_plane_settings`, `load_deploy_settings`, `load_session_client_settings` | `app.LoadControlPlaneSettings`, `app.LoadDeploySettings`, `app.LoadSessionClientSettings` → `*app.ControlPlaneSettings`, `*app.DeploySettings`, `*app.SessionClientSettings`; `app.SettingsError` |
| `_unused_env.check_environment`, `strict_mode`, `unused_env_messages` | `app.CheckEnvironment(env, warn)`, `app.StrictMode(env)`, `app.UnusedEnvMessages(env, known)`; `app.UnusedEnvironmentError` (`errors.Is(err, app.ErrUnusedEnvironment)`) |
| `deploy.plan_deploy(path, name=, dockerfile=, secret_bindings=, hardened=, ...)` | `app.PlanDeploy(ctx, path, app.PlanOptions{...})` → `*app.DeployPlan` |
| `deploy.create_deployment(plan)`, `is_live`, `wait_until_live`, `worker_output`, `worker_logs_command` | `app.CreateDeployment`, `app.IsLive`, `app.WaitForDeploy`, `app.WorkerOutput`, `app.WorkerLogsCommand` |
| `deploy.resolve_git_context`, `require_committed`, `uncommitted_changes`, `parse_secret_bindings`, `resolve_secret_bindings`, `resolve_hardened` | `app.ResolveGitContext`, `app.RequireCommitted`, `app.UncommittedChanges`, `app.ParseSecretBindings`, `app.ResolveSecretBindings` (the hardened choice is `PlanOptions.Hardened`) |
| `deploy.DeployError`, `WorkerStartError`, `BuildFilesMissing`, `BuildRequired` | same names (`*app.DeployError`, ...); `app.BuildFilesMissing{Project, Names}` |
| `deploy_wait.DeployProgress`, `format_elapsed`, `wait_for_deploy`, `wait_until_active` | `app.DeployProgress`, `app.FormatElapsed`, `app.WaitForDeploy`, `app.WaitUntilActive` |
| `deploy_logs.fetch_worker_output`, `latest_attempt_output` | `app.FetchWorkerOutput`, `app.LatestAttemptOutput` |
| `dockerfile.generation_issues`, `write`, `missing`, `build_inputs` | `app.GenerationIssues`, `app.WriteBuildFiles`, `app.MissingBuildFiles`, `app.BuildInputs`; `app.DockerfileTemplate`, `app.DefaultDockerfile` |
| `errors.AgentProjectError`, `missing_agent_file`, `missing_agent_name`, `reserved_agent_name` | `*app.AgentProjectError{Message}`; the loaders return it |
| `logs.Level`, `parse_level`, `LogLine`, `LogSource`, `resolve`, `read`, `follow`, `logs_command`, `LogsError`, `LogRetentionError` | `app.Level`, `app.ParseLevel`, `app.LogLine` (`IsContinuation`, `IsPlatform`, `ToRecord`), `app.LogSource`, `app.ResolveLogSource`, `app.ReadLogs`, `app.FollowLogs`, `app.LogsCommandOf`, `*app.LogsError`, `*app.LogRetentionError` |
| `shutdown.shutdown(name, agent_id=)` → `ShutdownResult` | `app.Shutdown(ctx, env, name, agentID)` → `app.ShutdownResult`; `*app.ShutdownError` |
| `catalog.list_workspace_agents_from_env`, `list_workspace_agents`, `CatalogError` | `app.ListWorkspaceAgentsFromEnv`, `app.ListWorkspaceAgents`, `*app.CatalogError` |
| `chat.open_session(agent_name=, path=)`, `run_turn(session, text, output)`, `report_startup_notices`, `require_reachable` | `app.OpenSession(ctx, name, path, env, loader)`, `app.RunTurn(ctx, session, text, output)`, `app.ReportStartupNotices`, `app.RequireReachable` |
| `chat.ChatOutput` (the terminal side: `_cli_chat._TerminalChat`) | `app.ChatOutput` (`Reply`, `ReplyDone`, `ToolCall`, `ToolPartialResult`, `ToolResult`, `AskApproval`, `Notice`, `TurnFailed`, `TurnCancelled`); the terminal renders it in `cmd/agents/chat.go` |
| `chat.ApprovalAnswer` (`ONCE`, `SESSION`, `DENY`), `ChatError`, `AgentUnreachableError` | `app.ApprovalOnce`, `app.ApprovalSession`, `app.ApprovalDeny`; `*app.ChatError`, `*app.AgentUnreachableError` |
| `app_server.run(path, session_socket=, environment_socket=)`, `LocalSessionServer`, `AppServerReady`, `remove_stale_socket` | `app.ServeApp(ctx, agent, sessionSocket, environmentSocket, onReady)`, `app.NewLocalSessionServer`, `app.AppServerReady{Ready, Socket, AgentName, SDKVersion, PID}`; the socket's client is `internal/transport/socket` |
| `runtime_logs.terminal_safe(text, keep_newlines=)` | `app.TerminalSafe(text)`, `app.TerminalSafeKeepNewlines(text)` |
| `code_version.code_identity` | `agents.Description.SDKVersion`; the deploy's `DeployPlan.SDKVersion` |
| `_cli_commands.init` (`project`, `git`, `api_key`, `model`) | `internal/app/initcmd`: `CheckName`, `CheckFolder`, `Write`, `Discard`, `GoMod`, `MainGo`, `Dockerfile`, `Gitignore`, `Readme`, `Context`, `Init`, `GitError`, `CheckedAPIKey`, `WriteEnv`, `OpenStudio`, `ServedModel`, `LoadDotEnv` |
| `_cli_commands.skills` (`install`, bundled skills) | `internal/app/skills`: `Skills`, `Names`, `Install` (`Added`, `Updated`, `Unchanged`) |
| `sdk.app.worker.runner` (`run_worker`, `run_shared_worker`, `serve`) | `internal/app/workerrunner`: `RunWorker`, `RunSharedWorker`, `Serve` reach the worker's entry point (`worker.Run(ctx, worker.Options)` in `internal/app/worker`) through `Register`; without one they return `workerrunner.ErrNotAvailable` |
| `agents` (the typer CLI) | `cmd/agents` (cobra): `init`, `chat`, `info`, `list`, `logs`, `serve`, `app-server`, `deploy`, `shutdown`, `skills add`, and the hidden `run-worker`, `run-shared-worker`; `--env-file` reads a `.env` as `uv run --env-file` does |

## Durable worker (Temporal)

The Session Workflow and its activities, mirroring `mistralai.vibe_agents.session_workflow` and
`vibe_agents.sdk.app.worker`. The Go harness runs a whole Turn in one activity, so the Workflow drives a Turn
through a `TurnDriver` (the in-process harness, or a host's own) instead of one activity per model call.

| Python | Go |
|--------|----|
| `run_worker(agent, workflow_name=, deployment_name=)`, `serve(app)` | `worker.Run(ctx, worker.Options{...})` (`internal/app/worker`): `Agent`, `WorkflowName`, `DeploymentName`, `TemporalAddress`, `Namespace`, `TaskQueue`, `APIKey`, `AgentsAPIURL`, `Identity`, `OnReady` |
| `run_shared_worker()` | `worker.Run` with `Options.SharedWorker` and `Options.CompileSharedAgent` (the Workflow `agents_sdk_shared_worker`) |
| `AppSettings` limits (`DEFAULT_SESSION_LIFETIME_SECONDS`, idle timeout, grace, `max_history_updates`) | `Options.LifetimeLimitSeconds`, `IdleTimeoutSeconds`, `LimitGraceSeconds`, `MaxHistoryUpdates`, `TurnTimeoutSeconds`, `CallbackTimeoutSeconds`; the `Default*` constants |
| `_UnifiedHarnessControlPlaneWorkflow` | `worker.SessionWorkflow` (registered under the agent's name): the `send_message`, `start_turn`, `steer_turn`, `submit_callback_result`, `upsert_instructions`, `delete_instructions`, `add_session_inbound`, `remove_session_inbound`, `add_session_outbound`, `remove_session_outbound`, `set_session_outbounds` and `deliver_inbound_event` Updates, the `list_session_inbounds` and `list_session_outbounds` queries, and the `submit_command` signal |
| `session_workflow` wire (commands, verdicts, Update names, Task Protocol history, events, start input and output) | `internal/sessionworkflow` |
| `WorkflowSessionBinding`, the Runtime's turn driver | `worker.TurnDriver` (`Open`, `StartTurn`, `PollTurn`, `Steer`, `Interrupt`, `Answer`, `UpsertInstructions`, `DeleteInstructions`, `Cancel`, `ReleaseSandbox`, `State`, `Close`); `worker.NewHarnessTurnDriver()` runs the agent in-process |
| `session_limits.SessionLimitClock`, `session_is_idle`, `SANDBOX_IDLE` | `worker.SessionLimitClock` (`Next`, `SessionWasBusy`, `SandboxIdleActed`), `worker.SessionIsIdle`, `worker.SandboxIdle`; `Options.SandboxReleaseAfterIdleSeconds` |
| `start_input.read_start_input`, `reject_start_input`, `session_settings` | `worker.ReadStartInput(params, agent, bound)`, `worker.StartInputRefusal`, `worker.RejectStartInput`; a refused start input fails the Session with its failure code |
| `revival.revived_run`, `HISTORY_NOT_RESTORED` | the Workflow reads `read_session_history` before a revived run opens; `worker.HistoryNotRestored` |
| `callbacks.WorkflowCallbackStore` | `worker.CallbackStore` (`Open`, `Submit`, `WaitingActionIDs`, `Retire`) |
| `control_plane` (the Session control-plane procedures) | `worker.ControlPlane` and `worker.NewHTTPControlPlane(baseURL, apiKey, httpClient)`; `worker.EventPublisher`, `worker.SessionsEventPublisher` |
| `inbound_handlers`, `session_inbound_sender` | `worker.InboundRouter` (`HoldsInbound`, `Receive`) and `worker.InboundSession` (`SendMessage`, `Prompt`, `Context`, `State`); `worker.OutboundSink` for a Session's events. The channels package adapts to them (see below) |
| `usage_telemetry.ModelUsageSink`, `SessionTelemetrySink`, `worker_usage_telemetry` | `worker.NewUsageTelemetry(tracker, poster, tracer)` (`Options.Telemetry`): one `agents.completion.done` per model attempt and one `agents.turn.done` per Turn |
| `observability.HarnessTurnObservability`, `studio_tracing` | `telemetry.StudioTracer` (`internal/transport/telemetry`): `telemetry.NewStudioTracer(opts)`, `ConfigureStudio`, `ShutdownStudio` |
| `transport.telemetry` (`CompletionDone`, `TurnDone`, `CompactionDone`, `InboundEventDone`, `agent_registration_failed`, `telemetry_enabled`) | `internal/transport/telemetry`: the same event types with `.Event()`, `telemetry.AgentRegistrationFailed`, `telemetry.Enabled`, `telemetry.ServerURL` |
| `transport.datalake` (`track`, `atrack`, `is_otel_enabled`) | `telemetry.Tracker` (`NewTracker`, `Track`), `telemetry.NewOTLPLogExporter`, `telemetry.Poster` (`/v1/datalake/events`), `telemetry.UsageDelivery` (the bounded background queue) |
| `transport.local_tracing.LocalGenAITracing` | `telemetry.StudioTracer` on a local runtime's Turns (opt in with `Options.Telemetry`) |
| `listen_mailbox` (the mailbox workflow of a listened agent) | `worker.BuildMailboxWorkflow`, `worker.MailboxWorkflowName` (`listen_mailbox.go`, `listen_mailbox_activities.go`); as in Python 1.2.1, no command starts it |
| `inbound_ledger` | `internal/app/worker/inbound_ledger.go` |
| `customer_metadata` | `internal/app/worker/customer_metadata.go` |
| `model_clients`, `SessionCompletionIdentity.for_caller`, `completion_http_headers_provider` | `internal/app/worker/model_clients.go`; `harness.MistralProvider.Headers`, `withCompletionIdentity` in `OpenSession` |
| `runtime_metrics`, `observe_koyeb_sandboxes()`, `observe_model_attempts()` | `internal/app/worker/runtime_metrics.go`; `runWithClient` → `mistral.SetKoyebMetrics` (gated by `AGENTS_SDK_RUNTIME_METRICS_ENABLED`); `RuntimeMetrics.ObserveModelCall` |
| `WorkflowSessionBinding.runtime_metrics` | `workflow_metrics.go` (one `WorkflowRuntimeMetrics` per run) |
| `progress_notice`, `sandbox_progress` | `internal/app/worker/progress_notice.go`, `sandbox_progress.go` |
| `sandbox_lifecycle` (+ harness `SandboxCheckpoints`), `sandbox_lifecycle_factory` | `internal/app/worker/sandbox_lifecycle.go`; `Options.SandboxLifecycleFactory` (checkpoints by default for Blokhus) |
| `SandboxResource.on_provisioning`, its `durability` | `sandbox.Manager.Provisioning`, `sandbox.Manager.Durability` (`worker.bindSessionSandbox`) |
| `sandbox_access` | `internal/app/worker/sandbox_access.go` |
| `content_encryption` (worker), `open_start_input`, `sealed_continue_as_new_input` | `internal/app/worker/content_encryption.go`: `OpenStartInput` (called first by the Session Workflow), `SealedContinueAsNewInput` |
| `seal_compact_for_codec` / `open_compact_from_codec` | `worker.SealCompactForCodec` / `worker.OpenCompactFromCodec` (zstd over 64 KiB) |
| `MistralWorkflowsPayloadCodec` (mode partial), `use_worker_payload_encryption` | `worker.SealingPayloadCodec`, `worker.NewSealingDataConverter` (set in `worker.Run`) |
| `sealable_activity`, `with_sealed_activities`, `_sealed_activity_name`, `seal_activity_payloads`, `refuse_plain_activity_payloads` | `registerSealable`, `executeSealable` (`<name>_sealed`); a keyed worker's plain activities refuse |
| `_sealed_failure` / `_opened_failure`, `ENCRYPTED_ERROR_TEXT`, `scheduled_argument_bytes` | `sealFailure` / `openedFailure`, `worker.EncryptedErrorText`, `scheduledArgumentBytes` |
| `EncryptedSessionV1HarnessEventPublisher`, `seal_v1_entry` | `publishSealedEntry`, `worker.SealedV1Entry` |
| `sends_user_training_choice`, `compliance_headers` | `worker.Options.SendsUserTrainingChoice`, `worker.Options.ComplianceHeaders` |
| `user_org_tier.with_user_org_tier` / `read_user_org_tier` | `withUserOrgTier` / `readUserOrgTier` |
| `SessionCaller.session_start_headers`, `read_customer_metadata` | `worker.SessionCaller.SessionStartHeaders`, `worker.ReadSessionCaller`, `worker.ReadCustomerMetadata` |
| `completion_config_type`, `completion_history_mode` | `harness.ProviderTypeOf`, `ModelCall.Provider` / `ModelCall.HistoryMode` |
| `transport.datalake` OTLP gRPC branch | `internal/transport/telemetry/otel.go` |

### The channels seam

`internal/channels/workerchannels` adapts `agents/experimental/channels` to the worker: an inbound becomes a
`worker.InboundRouter` (and the mailbox's handlers), and outbounds a `worker.OutboundSink`. `agents serve` and the
worker use it through `workerbridge`. As in Python 1.2.1, outbounds receive no events.
