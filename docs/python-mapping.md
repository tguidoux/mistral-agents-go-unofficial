# Python → Go name mapping

Every public name of `mistralai.agents` (`mistralai/agents/__init__.py`, `__all__`, mistralai-agents 1.2.1) and its
Go counterpart in package `agents` (`github.com/tguidoux/mistralai-agents-go/agents`), unless another package is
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
| `pattern` | `agents/pattern` (TODO, later phase) |
| `redaction` | `agents/redaction` (TODO, later phase); `agents.RedactionPolicy` + `agents.WithRedaction` for `Agent(redaction=)` |
| `testing` | `agents/testing` (import it under another name, such as `script`, next to the standard `testing`) |

## Agent and settings

| Python | Go |
|--------|----|
| `Agent` | `*agents.Agent`, built with `agents.New(model, opts...)`; copy with `agent.With(opts...)` / `agent.WithModel(...)` |
| `Agent(instructions=)` | `agents.WithInstructions` |
| `Agent(keyed_instructions=)` | `agents.WithKeyedInstruction(key, content)` / `agents.WithKeyedInstructions(map)` |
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
| `Agent(subagent_policy=)` | `agents.WithSubagentPolicy` |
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
| `Agent(channels=)` | TODO: `agents/experimental` (later phase) |
| `Agent.run` | `agent.Run(ctx, content, opts...) (agents.TurnState, error)`; `Agent.run(output_type=T)` is `agents.RunAs[T](ctx, agent, content, opts...)` or `agents.WithOutput(schema)` / `agents.WithOutputOf[T]()` |
| `Agent.run(on_approval=, on_sign_in=, on_client_tool=, on_event=, idempotency_key=, timeout=)` | `agents.OnApproval`, `agents.OnSignIn`, `agents.OnClientTool` / `agents.OnClientToolFunc`, `agents.OnEvent`, `agents.WithIdempotencyKey`, `agents.WithTimeout` |
| `Agent.start_session` | `agent.StartSession(ctx, opts...)` (+ `agents.WithHistory(...)`); `session_inputs=`, `agent=` and `channels=` are TODO |
| `Agent.session` | `agent.Session(id, opts...)` (sends nothing); `agent.GetSession(ctx, id, opts...)` also checks it exists |
| `Agent.override(model=)` | `agent.Override(*testing.ScriptedModel)` |
| `Agent.local_runtime` | `agent.OnRuntime(*agents.LocalRuntime)` / `agents.WithRuntime(runtime)` |
| `Agent.load_from(agent_name=, agent_id=, server_url=, api_key=, client=)` | `agents.LoadFrom(agents.LoadFromOptions{...})` (import `agents/remote` to register the transport); `agent.Remote()` is the deployment |
| `Agent.load_session(session_id, server_url=, api_key=, client=)` | `agents.LoadSession(ctx, sessionID, serverURL, apiKey, client, opts...)` |
| `remote_transport.upload_file(deployment, source, name=, media_type=)` | `agent.UploadFile(ctx, source, agents.UploadOptions{...})` on a loaded agent |
| `AgentSettings` | `agents.AgentSettings` |
| `AgentSettingsPatch` | `agents.AgentSettingsPatch` |
| `SessionAgentSettingsPatch` | `agents.SessionAgentSettingsPatch` |
| `SessionAgentCustomization` | `agents.SessionAgentCustomization` |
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
| `State` | TODO (serialized unified state, later phase) |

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
| `local_runtime(journal_factory=JsonFileSessionJournal.in_directory(d))` | `LocalRuntimeOptions{JournalDir: d}` (or `Journals:`) |
| `local_runtime(event_log_directory=)` | `LocalRuntimeOptions{EventLogDir: ...}` |
| `Session.upload_file` (local embedding) | `session.UploadFile(ctx, source, agents.UploadOptions{...})`, `agents.EmbedFile` |
| `upload_file` (deployed agents) | `agent.UploadFile(ctx, source, agents.UploadOptions{...})` on a loaded agent; `internal/transport/remote.Transport.UploadFile` |
| (transport seam) | `agents.Transport`: `agents/local_transport.go` in-process, `internal/transport/remote.Transport` for deployed agents (`agents/remote` registers it) |
| `transport.remote.ContentKey(key, previous_key)` | `remote.NewContentKey(main, previous)` (`internal/transport/remote`); `agents.ClientOptions.ContentEncryptionKey` |
| `transport.socket.SocketSessionTransport`, `unix_jsonrpc` | `internal/transport/socket` (`Call`, `WaitUntilServed`, `WireErrorName`), `internal/transport/unixjsonrpc` (`Call`, `Listen`, `Serve`) |
| `transport.strict_sources` (`AGENTS_SDK_STRICT_SOURCES`) | `remote.StrictSources()`; a start enforces it |
| `transport.annotation_keys`, `completion_attribution` | `internal/sessionworkflow` (`HarnessTurnIDAnnotation`, `CompletionAttributionOf`) |
| `experimental.session_protocol.attach(session)` | `experimental.Attach(session)` (`agents/experimental`): `Info`, `ReadSession`, `ListHistory`, `ListTurns`, `Rename`, `Archive`, `AnswerCallback`, `AnswerApproval`, `UploadFile`, `Events`, `LastEventID`, `Close` |
| `testing.ScriptedModel`, `testing.call`, `testing.reply`, `testing.run_typescript` | `testing.NewScriptedModel(...)`, `testing.Call`, `testing.Reply`, `testing.RunTypescript` (+ `testing.Fail`, `AssertConsumed`, `Transcript`, `ToolNames`) |
| `State` | TODO (later phase) |
| `pattern` | TODO (later phase, `agents/pattern`) |
| `redaction` (module) | TODO (later phase, `agents/redaction`) |
