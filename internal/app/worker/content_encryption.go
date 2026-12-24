package worker

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/remote"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.content_encryption: how the worker runs encrypted
// Sessions. Experimental.
//
// A Session runs in the form its start input carries: content_encrypted decides, never the key. A worker with
// AGENTS_SDK_ENCRYPTION_KEY runs only encrypted Sessions; a worker without the key refuses an encrypted Session at
// start, before any content moves. A value a client sealed reaches the Workflow as ciphertext and is opened here
// with the key; a value this Workflow's previous run carried across Continue-As-New went through the codec and is
// only wrapped (seal_for_codec), so it opens without the key.

// The settings of the worker's key of encrypted Sessions (Python sdk.content_encryption.ContentEncryptionSettings).
const (
	EncryptionKeyEnv         = "AGENTS_SDK_ENCRYPTION_KEY"
	EncryptionPreviousKeyEnv = "AGENTS_SDK_ENCRYPTION_PREVIOUS_KEY"
	continueAsNewKey         = "continue_as_new"
	encryptedFieldType       = "__encrypted_str__"
	noSessionKey             = "A sealed value reaches only an encrypted Session on a worker with the encryption key"
)

// WorkerContentKey is the worker's key, from AGENTS_SDK_ENCRYPTION_KEY and AGENTS_SDK_ENCRYPTION_PREVIOUS_KEY, or nil
// when unset (Python worker_content_key). getenv nil reads the process's environment.
func WorkerContentKey(getenv func(string) string) (*remote.ContentKey, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	key, previous := strings.TrimSpace(getenv(EncryptionKeyEnv)), strings.TrimSpace(getenv(EncryptionPreviousKeyEnv))
	if key == "" {
		if previous != "" {
			return nil, agents.NewSdkError("AGENTS_SDK_ENCRYPTION_PREVIOUS_KEY needs AGENTS_SDK_ENCRYPTION_KEY")
		}
		return nil, nil
	}
	return remote.NewContentKey(key, previous)
}

func startRefused(message string) error {
	return &StartInputRefusal{Message: message, Code: sessionworkflow.FailureStartInputInvalid}
}

// SealForCodec wraps value as an EncryptedValue the Workflows codec seals on its way out (Python seal_for_codec).
func SealForCodec(value any) (map[string]any, error) {
	data, err := pythonCompactJSON(value)
	if err != nil {
		return nil, err
	}
	return map[string]any{"field_type": encryptedFieldType, "data": data}, nil
}

// OpenFromCodec reads a value the Workflows codec opened (Python open_from_codec).
func OpenFromCodec(sealed map[string]any) (any, error) {
	data, _ := sealed["data"].(string)
	var value any
	if err := json.Unmarshal([]byte(data), &value); err != nil {
		return nil, err
	}
	return value, nil
}

const (
	compressedPrefix   = "zstd:"
	compressAboveBytes = 64 * 1024
)

// SealCompactForCodec is SealForCodec with a value whose JSON reaches 64 KiB stored as "zstd:" and the base64 of a
// zstd level 3 frame (Python seal_compact_for_codec), so a large continuation stays under the payload limits.
func SealCompactForCodec(value any) (map[string]any, error) {
	data, err := pythonCompactJSON(value)
	if err != nil {
		return nil, err
	}
	if len(data) >= compressAboveBytes {
		encoder, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(3)))
		if err != nil {
			return nil, err
		}
		compressed := encoder.EncodeAll([]byte(data), nil)
		_ = encoder.Close()
		data = compressedPrefix + base64.StdEncoding.EncodeToString(compressed)
	}
	return map[string]any{"field_type": encryptedFieldType, "data": data}, nil
}

// OpenCompactFromCodec reads a value SealCompactForCodec wrapped, plain or compressed (Python
// open_compact_from_codec).
func OpenCompactFromCodec(sealed map[string]any) (any, error) {
	data, err := openCompactRaw(sealed)
	if err != nil {
		return nil, err
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	return value, nil
}

// openCompactRaw is the JSON a SealCompactForCodec value holds (Python _expand).
func openCompactRaw(sealed map[string]any) ([]byte, error) {
	data, _ := sealed["data"].(string)
	rest, ok := strings.CutPrefix(data, compressedPrefix)
	if !ok {
		return []byte(data), nil
	}
	compressed, err := base64.StdEncoding.DecodeString(rest)
	if err != nil {
		return nil, err
	}
	decoder, err := zstd.NewReader(nil)
	if err != nil {
		return nil, err
	}
	defer decoder.Close()
	return decoder.DecodeAll(compressed, nil)
}

// pythonCompactJSON is json.dumps(value, ensure_ascii=False, separators=(",", ":")).
func pythonCompactJSON(value any) (string, error) {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	encoded := strings.TrimSuffix(out.String(), "\n")
	return strings.ReplaceAll(strings.ReplaceAll(encoded, `\u2028`, "\u2028"), `\u2029`, "\u2029"), nil
}

// openSealed opens one EncryptedValue a client sealed: its data is the codec's ciphertext (Python ContentKey.open).
func openSealed(key *remote.ContentKey, sealed map[string]any) (any, error) {
	opened, err := key.OpenDocument(map[string]any{"field_type": encryptedFieldType, "data": sealed["data"]})
	if err != nil {
		return nil, err
	}
	object, _ := opened.(map[string]any)
	data, _ := object["data"].(string)
	var value any
	if err := json.Unmarshal([]byte(data), &value); err != nil {
		return nil, agents.NewSessionDecryptionError("A sealed value does not hold JSON")
	}
	return value, nil
}

// SealValue seals value with key as a client does, so the worker reads it with openSealed (Python ContentKey.seal).
func SealValue(key *remote.ContentKey, value any) (map[string]any, error) {
	wrapped, err := SealForCodec(value)
	if err != nil {
		return nil, err
	}
	sealed, err := key.SealDocument(wrapped)
	if err != nil {
		return nil, err
	}
	object, _ := sealed.(map[string]any)
	return object, nil
}

// OpenStartInput is params with its sealed values opened, or a *StartInputRefusal when this worker cannot run it
// (Python open_start_input). carried says the run continues its own Workflow, whose sealed values went through the
// codec.
func OpenStartInput(params sessionworkflow.SessionWorkflowStartInput, key *remote.ContentKey, carried bool) (
	sessionworkflow.SessionWorkflowStartInput, error) {
	if key == nil {
		if params.ContentEncrypted {
			return params, startRefused("This worker has no encryption key, so it does not run encrypted Sessions")
		}
		return params, nil
	}
	if !params.ContentEncrypted {
		return params, nil
	}
	if params.SessionProtocol == nil || *params.SessionProtocol != "session_v1" {
		return params, startRefused("An encrypted Session runs only the Session v1 protocol")
	}
	openValue := func(value map[string]any) (any, error) {
		if carried {
			return OpenFromCodec(value)
		}
		opened, err := openSealed(key, value)
		if err != nil {
			return nil, startRefused("A sealed value of the start does not open with this worker's encryption key")
		}
		return opened, nil
	}
	if params.EncryptedContinuationState != nil {
		opened, err := OpenCompactFromCodec(params.EncryptedContinuationState)
		if err != nil {
			return params, err
		}
		state, _ := opened.(map[string]any)
		params.ContinuationState = state
	}
	if params.EncryptedSessionInputs != nil {
		opened, err := openValue(params.EncryptedSessionInputs)
		if err != nil {
			return params, err
		}
		inputs, _ := opened.(map[string]any)
		params.SessionInputs = inputs
	}
	if params.EncryptedAdditionalInstructions != nil {
		opened, err := openValue(params.EncryptedAdditionalInstructions)
		if err != nil {
			return params, err
		}
		instructions, _ := opened.(string)
		agent := sessionworkflow.SessionAgentCustomization{}
		if params.Agent != nil {
			agent = *params.Agent
		}
		agent.AdditionalInstructions = instructions
		params.Agent = &agent
	}
	params.EncryptedSessionInputs, params.EncryptedAdditionalInstructions, params.EncryptedContinuationState = nil, nil, nil
	if params.InitialTurn != nil {
		message, err := OpenUserMessage(params.InitialTurn.WorkflowUserMessage, key, true)
		if err != nil {
			return params, startRefused("The first message does not open with this worker's encryption key")
		}
		turn := *params.InitialTurn
		turn.WorkflowUserMessage = message
		params.InitialTurn = &turn
	}
	if carried && params.AppContext != nil {
		if state, ok := params.AppContext[continueAsNewKey].(map[string]any); ok {
			if sealed, ok := state["encrypted"].(map[string]any); ok {
				opened, err := OpenCompactFromCodec(sealed)
				if err != nil {
					return params, err
				}
				appContext := maps.Clone(params.AppContext)
				appContext[continueAsNewKey] = opened
				params.AppContext = appContext
			}
		}
	}
	return params, nil
}

// SealedContinueAsNewInput is the continue-as-new input of an encrypted Session, with its content wrapped for the
// codec (Python sealed_continue_as_new_input). The next run opens it with OpenStartInput.
func SealedContinueAsNewInput(params sessionworkflow.SessionWorkflowStartInput) (sessionworkflow.SessionWorkflowStartInput, error) {
	var err error
	if params.ContinuationState != nil {
		if params.EncryptedContinuationState, err = SealCompactForCodec(params.ContinuationState); err != nil {
			return params, err
		}
		params.ContinuationState = nil
	}
	if len(params.SessionInputs) > 0 {
		if params.EncryptedSessionInputs, err = SealForCodec(params.SessionInputs); err != nil {
			return params, err
		}
	}
	params.SessionInputs = nil
	if params.Agent != nil && params.Agent.AdditionalInstructions != "" {
		agent := *params.Agent
		if params.EncryptedAdditionalInstructions, err = SealForCodec(agent.AdditionalInstructions); err != nil {
			return params, err
		}
		agent.AdditionalInstructions = ""
		params.Agent = &agent
	}
	if params.AppContext != nil {
		if state, ok := params.AppContext[continueAsNewKey]; ok {
			sealed, err := SealCompactForCodec(state)
			if err != nil {
				return params, err
			}
			appContext := maps.Clone(params.AppContext)
			appContext[continueAsNewKey] = map[string]any{"encrypted": sealed}
			params.AppContext = appContext
		}
	}
	return params, nil
}

// sessionKey is the worker's key in an encrypted Session; nil in a plain one, which opens nothing sealed (Python
// _session_key).
func sessionKey(key *remote.ContentKey, encrypted bool) *remote.ContentKey {
	if !encrypted {
		return nil
	}
	return key
}

// OpenUserMessage is message with the blocks and context messages a client sealed opened (Python
// open_user_message). A plain Session, or a worker without the key, leaves sealed parts sealed.
func OpenUserMessage(message sessionworkflow.WorkflowUserMessage, key *remote.ContentKey, encrypted bool) (
	sessionworkflow.WorkflowUserMessage, error) {
	key = sessionKey(key, encrypted)
	if key == nil || !hasSealedBlocks(message) {
		return message, nil
	}
	opened := message
	if message.Message != nil {
		opened.Message = make([]map[string]any, len(message.Message))
		for i, block := range message.Message {
			block, err := openBlock(block, key)
			if err != nil {
				return message, err
			}
			opened.Message[i] = block
		}
	}
	opened.ContextMessages = make([]map[string]any, len(message.ContextMessages))
	for i, context := range message.ContextMessages {
		content, ok := context["content"].([]any)
		if !ok {
			opened.ContextMessages[i] = context
			continue
		}
		var blocks []any
		for _, raw := range content {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			block, err := openBlock(block, key)
			if err != nil {
				return message, err
			}
			blocks = append(blocks, block)
		}
		copied := maps.Clone(context)
		copied["content"] = blocks
		opened.ContextMessages[i] = copied
	}
	return opened, nil
}

func hasSealedBlocks(message sessionworkflow.WorkflowUserMessage) bool {
	for _, block := range message.Message {
		if block["type"] == remote.SealedTag {
			return true
		}
	}
	for _, context := range message.ContextMessages {
		content, _ := context["content"].([]any)
		for _, raw := range content {
			if block, ok := raw.(map[string]any); ok && block["type"] == remote.SealedTag {
				return true
			}
		}
	}
	return false
}

func openBlock(block map[string]any, key *remote.ContentKey) (map[string]any, error) {
	if block["type"] != remote.SealedTag {
		return block, nil
	}
	sealed, _ := block["encrypted"].(map[string]any)
	opened, err := openSealed(key, sealed)
	if err != nil {
		return nil, err
	}
	object, ok := opened.(map[string]any)
	if !ok {
		return nil, errors.New("A sealed content block does not hold a block")
	}
	return object, nil
}

// OpenSealedText is the text a client sealed, such as instructions; plain text as it is (Python open_sealed_text).
// sealed is nil for plain text.
func OpenSealedText(plain string, sealed map[string]any, key *remote.ContentKey, encrypted bool) (string, error) {
	if sealed == nil {
		return plain, nil
	}
	key = sessionKey(key, encrypted)
	if key == nil {
		return "", errors.New(noSessionKey)
	}
	opened, err := openSealed(key, sealed)
	if err != nil {
		return "", err
	}
	text, ok := opened.(string)
	if !ok {
		return "", errors.New("A sealed text does not hold a string")
	}
	return text, nil
}

// OpenCallbackResult is the answer a client sealed, opened; a plain answer as it is (Python open_callback_result).
// An answer is sealed when it holds "encrypted" next to its callback_id.
func OpenCallbackResult(result map[string]any, key *remote.ContentKey, encrypted bool) (map[string]any, error) {
	sealed, ok := result["encrypted"].(map[string]any)
	if !ok {
		return result, nil
	}
	key = sessionKey(key, encrypted)
	if key == nil {
		return nil, errors.New(noSessionKey)
	}
	opened, err := openSealed(key, sealed)
	if err != nil {
		return nil, err
	}
	answer, ok := opened.(map[string]any)
	if !ok {
		return nil, errors.New("A sealed answer does not hold an answer")
	}
	if answer["callback_id"] != result["callback_id"] {
		return nil, errors.New("A sealed answer names another callback than its plain id")
	}
	return answer, nil
}

// ErrEncryptedChannels refuses an agent with channels on a worker with the encryption key (Python
// build_workflow_class's AgentProjectError).
var ErrEncryptedChannels = errors.New("This agent declares inbounds or outbounds (channels=), which encrypted Sessions " +
	"do not take: an outbound posts the Session's content, and the Session's channels are stored in clear. Unset " +
	"AGENTS_SDK_ENCRYPTION_KEY or drop channels=.")
