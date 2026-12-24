package remote

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
)

// The key of encrypted Sessions (Python sdk/content_encryption.py). A value is sealed as an EncryptedValue,
// whose data the Workflows codec format encrypts: AES-GCM under the customer's key, in mode "partial", where
// every {"field_type": "__encrypted_str__", "data": ...} object of a JSON document has its data replaced by
// base64(nonce || ciphertext). The Agents API never holds the key.

// SealedTag is the type of a sealed content block or history entry, and the kind of a sealed callback.
const SealedTag = "encrypted"

// encryptedFieldType is the field_type of an EncryptedValue.
const encryptedFieldType = "__encrypted_str__"

// nonceSize is the AES-GCM nonce the codec prefixes to the ciphertext.
const nonceSize = 12

// EncryptedValue is a sealed value on the wire (Python EncryptedValue).
type EncryptedValue struct {
	FieldType string `json:"field_type"`
	Data      string `json:"data"`
}

// ContentKey seals and opens the content of encrypted Sessions with the customer's key. The main key seals
// and opens; the previous key only opens.
type ContentKey struct {
	main      cipher.AEAD
	secondary cipher.AEAD
}

// NewContentKey returns the key of hex AES keys main and previous ("" for none), or SdkError when main is not
// a hex AES key of 16, 24 or 32 bytes.
func NewContentKey(main, previous string) (*ContentKey, error) {
	mainAEAD, err := aeadOf(main)
	if err != nil {
		// Never chain the cause: its text can quote the key.
		return nil, agents.NewSdkError("The encryption key must be a hex AES key of 16, 24 or 32 bytes")
	}
	key := &ContentKey{main: mainAEAD}
	if previous != "" {
		if key.secondary, err = aeadOf(previous); err != nil {
			return nil, agents.NewSdkError("The encryption key must be a hex AES key of 16, 24 or 32 bytes")
		}
	}
	return key, nil
}

func aeadOf(hexKey string) (cipher.AEAD, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(hexKey))
	if err != nil || len(raw) != 16 && len(raw) != 24 && len(raw) != 32 {
		return nil, errors.New("not an AES key")
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal seals value as the wire EncryptedValue: its data is the codec's base64 of nonce and ciphertext of the
// value's compact JSON (Python ContentKey.seal).
func (k *ContentKey) Seal(value any) (EncryptedValue, error) {
	plain, err := compactJSON(value)
	if err != nil {
		return EncryptedValue{}, agents.NewSdkError(err.Error())
	}
	data, err := k.SealField(plain)
	if err != nil {
		return EncryptedValue{}, err
	}
	return EncryptedValue{FieldType: encryptedFieldType, Data: data}, nil
}

// Open returns the value that sealed seals, or SessionDecryptionError when the key cannot open it (Python
// ContentKey.open).
func (k *ContentKey) Open(sealed EncryptedValue) (any, error) {
	data, err := k.OpenField(sealed.Data)
	if err != nil {
		return nil, agents.NewSessionDecryptionError("A sealed value of the Session does not open with this encryption key")
	}
	var value any
	if err := json.Unmarshal([]byte(data), &value); err != nil {
		return nil, agents.NewSessionDecryptionError("A sealed value does not hold JSON")
	}
	return value, nil
}

// compactJSON is json.dumps(value, ensure_ascii=False, separators=(",", ":")), as Python's seal_for_codec writes.
func compactJSON(value any) (string, error) {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}

// SealField seals one EncryptedValue's data as the Workflows codec does: base64(nonce || AES-GCM ciphertext) under
// the main key.
func (k *ContentKey) SealField(data string) (string, error) {
	nonce := make([]byte, nonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", agents.NewSdkError("the seal could not draw a nonce")
	}
	return base64.StdEncoding.EncodeToString(append(nonce, k.main.Seal(nil, nonce, []byte(data), nil)...)), nil
}

// OpenField opens one EncryptedValue's sealed data with the main key, else the previous one.
func (k *ContentKey) OpenField(sealed string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(raw) < nonceSize {
		return "", errCannotOpen
	}
	plain, err := k.main.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
	if err != nil && k.secondary != nil {
		plain, err = k.secondary.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
	}
	if err != nil {
		return "", errCannotOpen
	}
	return string(plain), nil
}

// SealDocument returns document with the data of each EncryptedValue in it sealed, as the worker's codec does.
func (k *ContentKey) SealDocument(document any) (any, error) {
	encoded, err := json.Marshal(document)
	if err != nil {
		return nil, agents.NewSdkError(err.Error())
	}
	var tree any
	if err := json.Unmarshal(encoded, &tree); err != nil {
		return nil, agents.NewSdkError(err.Error())
	}
	err = sealFields(tree, func(data string) (string, error) {
		nonce := make([]byte, nonceSize)
		if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
			return "", agents.NewSdkError("the seal could not draw a nonce")
		}
		return base64.StdEncoding.EncodeToString(append(nonce, k.main.Seal(nil, nonce, []byte(data), nil)...)), nil
	})
	if err != nil {
		// Never return the document half sealed: what it holds in clear would be sent as sealed.
		return nil, err
	}
	return tree, nil
}

// OpenDocument returns document with each EncryptedValue in it opened back to its plain data, or
// SessionDecryptionError when the key cannot open one.
func (k *ContentKey) OpenDocument(document any) (any, error) {
	encoded, err := json.Marshal(document)
	if err != nil {
		return nil, agents.NewSdkError(err.Error())
	}
	var tree any
	if err := json.Unmarshal(encoded, &tree); err != nil {
		return nil, agents.NewSdkError(err.Error())
	}
	err = sealFields(tree, func(data string) (string, error) {
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil || len(raw) < nonceSize {
			return "", errCannotOpen
		}
		plain, err := k.main.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
		if err != nil && k.secondary != nil {
			plain, err = k.secondary.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
		}
		if err != nil {
			return "", errCannotOpen
		}
		return string(plain), nil
	})
	if err != nil {
		return nil, agents.NewSessionDecryptionError("A sealed value of the Session does not open with this encryption key")
	}
	return tree, nil
}

var errCannotOpen = errors.New("the key cannot open the sealed value")

// sealFields walks tree and replaces the data of each EncryptedValue with what transform returns for it.
func sealFields(tree any, transform func(string) (string, error)) error {
	switch node := tree.(type) {
	case map[string]any:
		if node["field_type"] == encryptedFieldType {
			if data, ok := node["data"].(string); ok {
				sealed, err := transform(data)
				if err != nil {
					return err
				}
				node["data"] = sealed
			}
			return nil
		}
		for _, value := range node {
			if err := sealFields(value, transform); err != nil {
				return err
			}
		}
	case []any:
		for _, value := range node {
			if err := sealFields(value, transform); err != nil {
				return err
			}
		}
	}
	return nil
}

// SealedBlocks seals each content block of blocks that is not already sealed (Python _sealed_blocks): a
// sealed block is the wire's encrypted content block, type "encrypted", holding the sealed block.
func SealedBlocks(key *ContentKey, blocks agents.ContentBlocks) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, 0, len(blocks))
	for _, block := range blocks {
		encoded, err := json.Marshal(block)
		if err != nil {
			return nil, agents.NewSdkError(err.Error())
		}
		var object map[string]any
		if err := json.Unmarshal(encoded, &object); err != nil {
			return nil, agents.NewSdkError(err.Error())
		}
		if object["type"] == SealedTag {
			out = append(out, encoded)
			continue
		}
		sealed, err := key.Seal(object)
		if err != nil {
			return nil, err
		}
		wire, err := json.Marshal(map[string]any{"type": SealedTag, "encrypted": sealed})
		if err != nil {
			return nil, agents.NewSdkError(err.Error())
		}
		out = append(out, wire)
	}
	return out, nil
}

// SealedOutputType seals an output type, as a message's blocks are (Python sealed_message).
func SealedOutputType(key *ContentKey, schema json.RawMessage) (json.RawMessage, error) {
	var value any
	if err := json.Unmarshal(schema, &value); err != nil {
		return nil, agents.NewSdkError(err.Error())
	}
	sealed, err := key.Seal(value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(sealed)
}

// OpenedFrame returns one /events frame of an encrypted Session with each sealed part opened to its plain
// form (Python opened_frame). It raises SessionDecryptionError when the key cannot open a part.
func OpenedFrame(key *ContentKey, event map[string]any) (map[string]any, error) {
	payload, ok := event["payload"].(map[string]any)
	if !ok {
		return event, nil
	}
	payload = cloneMap(payload)
	switch stringValue(payload["type"]) {
	case "history_entry_added", "history_entry_completed":
		entry, _ := payload["entry"].(map[string]any)
		if !isSealed(entry, "type") {
			return event, nil
		}
		opened, err := key.Open(sealedValueOf(entry["encrypted"]))
		if err != nil {
			return nil, err
		}
		plain, ok := opened.(map[string]any)
		if !ok {
			return nil, agents.NewSessionDecryptionError("A sealed history entry does not hold an entry")
		}
		// The control plane updates index, generation_status and updated_at, so the plain ones are current.
		for _, name := range []string{"index", "generation_status", "updated_at"} {
			delete(plain, name)
			if value, ok := entry[name]; ok {
				plain[name] = value
			}
		}
		payload["entry"] = plain
	case "history_entry_patched_encrypted":
		opened, err := key.Open(sealedValueOf(payload["patches"]))
		if err != nil {
			return nil, err
		}
		payload = map[string]any{"type": "history_entry_patched", "entry_id": payload["entry_id"],
			"entry_index": payload["entry_index"], "patches": opened}
	case "callback_opened":
		callback, _ := payload["callback"].(map[string]any)
		if !isSealed(callback, "kind") {
			return event, nil
		}
		opened, err := key.Open(sealedValueOf(callback["encrypted"]))
		if err != nil {
			return nil, err
		}
		payload["callback"] = opened
	case "turn_started", "turn_updated", "turn_terminated":
		if turn, ok := payload["turn"].(map[string]any); ok {
			opened, err := openedTerminationHolder(key, turn)
			if err != nil {
				return nil, err
			}
			payload["turn"] = opened
		}
	case "session_updated":
		if session, ok := payload["session"].(map[string]any); ok {
			opened, err := openedTerminationHolder(key, session)
			if err != nil {
				return nil, err
			}
			payload["session"] = opened
		}
	}
	out := cloneMap(event)
	out["payload"] = payload
	return out, nil
}

// openedTerminationHolder opens the sealed output of a Turn's or Session's termination (Python
// _opened_termination_holder). The wire dumps the Session model by alias; an in-process dump by field name
// opens too.
func openedTerminationHolder(key *ContentKey, holder map[string]any) (map[string]any, error) {
	termination, ok := holder["termination"].(map[string]any)
	if !ok {
		return holder, nil
	}
	for _, name := range []string{"encryptedOutput", "encrypted_output"} {
		if sealed, ok := termination[name].(map[string]any); ok {
			output, err := key.Open(sealedValueOf(sealed))
			if err != nil {
				return nil, err
			}
			opened := cloneMap(termination)
			delete(opened, name)
			opened["output"] = output
			out := cloneMap(holder)
			out["termination"] = opened
			return out, nil
		}
	}
	return holder, nil
}

// OpenedCallbacksTree returns the open callbacks of an encrypted Session tree, each sealed callback opened
// (Python opened_callbacks_tree). A callback of a kind this SDK does not know is left out; a known kind that
// does not read raises SessionDecryptionError.
func OpenedCallbacksTree(key *ContentKey, tree *sessionsclient.SessionCallbacksResponse) (*sessionsclient.SessionCallbacksResponse, error) {
	out := &sessionsclient.SessionCallbacksResponse{}
	for _, item := range tree.Callbacks {
		var callback map[string]any
		if json.Unmarshal(item.Callback, &callback) != nil {
			continue
		}
		if isSealed(callback, "kind") {
			kind := stringValue(callback["callback_kind"])
			if !knownCallbackKinds[kind] {
				continue
			}
			opened, err := key.Open(sealedValueOf(callback["encrypted"]))
			if err != nil {
				return nil, err
			}
			plain, ok := opened.(map[string]any)
			if !ok || stringValue(plain["kind"]) != kind {
				return nil, agents.NewSessionDecryptionError(fmt.Sprintf(
					"The sealed callback %s does not hold a %s callback", stringValue(callback["id"]), kind))
			}
			callback = plain
		}
		encoded, err := json.Marshal(callback)
		if err != nil {
			return nil, agents.NewSdkError(err.Error())
		}
		out.Callbacks = append(out.Callbacks, sessionsclient.TreeCallback{SessionID: item.SessionID, Callback: encoded})
	}
	return out, nil
}

// knownCallbackKinds are the callback kinds this SDK models.
var knownCallbackKinds = map[string]bool{"approval": true, "user_input": true, "auth": true, "client_tool": true,
	"client_hook": true, "execute_code": true, "start_subagent": true}

func isSealed(value map[string]any, tag string) bool {
	return value != nil && stringValue(value[tag]) == SealedTag
}

func sealedValueOf(value any) EncryptedValue {
	object, _ := value.(map[string]any)
	data, _ := object["data"].(string)
	return EncryptedValue{FieldType: stringValue(object["field_type"]), Data: data}
}

func cloneMap(source map[string]any) map[string]any {
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}
