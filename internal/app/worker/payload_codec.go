package worker

import (
	"bytes"
	"encoding/json"
	"strings"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/converter"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/remote"
)

// This file mirrors the Workflows payload codec in mode "partial" (Python mistralai.workflows MistralWorkflowsPayloadCodec
// with PayloadEncryptionMode.PARTIAL, set by use_worker_payload_encryption): every EncryptedValue of a payload, an
// object {"field_type": "__encrypted_str__", "data": ...}, has its data replaced by base64(nonce || AES-GCM
// ciphertext) under the worker's key on its way to Temporal, and the payload records it in its encoding_options.
// The rest of the payload stays readable.

// The payload metadata the codec writes (Python PayloadMetadataKeys.ENCODING_OPTIONS and
// EncodedPayloadOptions.PARTIALLY_ENCRYPTED).
const (
	encodingOptionsKey  = "encoding_options"
	partiallyEncrypted  = "encrypted-partial"
	encryptedFieldBytes = `"__encrypted_str__"`
)

// SealingPayloadCodec seals the EncryptedValues of each payload with the worker's key.
type SealingPayloadCodec struct{ Key *remote.ContentKey }

// NewSealingDataConverter is the default data converter with the codec, the converter a worker with
// AGENTS_SDK_ENCRYPTION_KEY gives its Temporal client (Python use_worker_payload_encryption).
func NewSealingDataConverter(key *remote.ContentKey) converter.DataConverter {
	return converter.NewCodecDataConverter(converter.GetDefaultDataConverter(), &SealingPayloadCodec{Key: key})
}

// Encode seals the EncryptedValues of each payload that holds one.
func (c *SealingPayloadCodec) Encode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	out := make([]*commonpb.Payload, len(payloads))
	for i, payload := range payloads {
		out[i] = payload
		if !bytes.Contains(payload.GetData(), []byte(encryptedFieldBytes)) && !bytes.Contains(payload.GetData(), []byte(`\u`)) {
			continue
		}
		sealed, count, err := transformFields(payload.GetData(), c.Key.SealField)
		if err != nil {
			return nil, err
		}
		if count == 0 {
			continue
		}
		metadata := make(map[string][]byte, len(payload.GetMetadata())+1)
		for key, value := range payload.GetMetadata() {
			metadata[key] = value
		}
		metadata[encodingOptionsKey] = appendOption(metadata[encodingOptionsKey], partiallyEncrypted)
		out[i] = &commonpb.Payload{Metadata: metadata, Data: sealed}
	}
	return out, nil
}

// Decode opens the EncryptedValues of each payload the codec sealed.
func (c *SealingPayloadCodec) Decode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	out := make([]*commonpb.Payload, len(payloads))
	for i, payload := range payloads {
		out[i] = payload
		options := string(payload.GetMetadata()[encodingOptionsKey])
		if !hasOption(options, partiallyEncrypted) {
			continue
		}
		opened, _, err := transformFields(payload.GetData(), c.Key.OpenField)
		if err != nil {
			return nil, err
		}
		metadata := make(map[string][]byte, len(payload.GetMetadata()))
		for key, value := range payload.GetMetadata() {
			metadata[key] = value
		}
		if rest := removeOption(options, partiallyEncrypted); rest == "" {
			delete(metadata, encodingOptionsKey)
		} else {
			metadata[encodingOptionsKey] = []byte(rest)
		}
		out[i] = &commonpb.Payload{Metadata: metadata, Data: opened}
	}
	return out, nil
}

// transformFields rewrites the data of each EncryptedValue of a JSON document, and counts them.
func transformFields(data []byte, transform func(string) (string, error)) ([]byte, int, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		// Not JSON: nothing to seal (Python leaves it as it is).
		return data, 0, nil
	}
	count := 0
	var walk func(node any) error
	walk = func(node any) error {
		switch typed := node.(type) {
		case map[string]any:
			if typed["field_type"] == encryptedFieldType {
				if text, ok := typed["data"].(string); ok {
					transformed, err := transform(text)
					if err != nil {
						return err
					}
					typed["data"] = transformed
					count++
				}
				return nil
			}
			for _, value := range typed {
				if err := walk(value); err != nil {
					return err
				}
			}
		case []any:
			for _, value := range typed {
				if err := walk(value); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(tree); err != nil {
		return nil, 0, err
	}
	if count == 0 {
		return data, 0, nil
	}
	encoded, err := pythonCompactJSON(tree)
	return []byte(encoded), count, err
}

func appendOption(options []byte, option string) []byte {
	if len(options) == 0 {
		return []byte(option)
	}
	return []byte(string(options) + "," + option)
}

func hasOption(options, option string) bool {
	for _, value := range strings.Split(options, ",") {
		if value == option {
			return true
		}
	}
	return false
}

func removeOption(options, option string) string {
	var kept []string
	for _, value := range strings.Split(options, ",") {
		if value != option && value != "" {
			kept = append(kept, value)
		}
	}
	return strings.Join(kept, ",")
}
