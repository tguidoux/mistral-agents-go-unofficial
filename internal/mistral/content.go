package mistral

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Content is a message content: either plain text or a list of chunks (Python `str | list[ContentChunk]`).
// The zero value is the empty text.
type Content struct {
	Text   string
	Chunks []ContentChunk
}

// TextContent returns text content.
func TextContent(text string) Content { return Content{Text: text} }

// ChunksContent returns chunk content.
func ChunksContent(chunks ...ContentChunk) Content { return Content{Chunks: chunks} }

// IsChunks reports whether the content is a chunk list.
func (c Content) IsChunks() bool { return c.Chunks != nil }

// String returns the text of the content: the plain text, or the text of its text chunks joined.
func (c Content) String() string {
	if !c.IsChunks() {
		return c.Text
	}
	var b strings.Builder
	for _, chunk := range c.Chunks {
		if text, ok := chunk.(*TextChunk); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}

// MarshalJSON encodes the content as a string or an array of chunks.
func (c Content) MarshalJSON() ([]byte, error) {
	if c.IsChunks() {
		return json.Marshal(c.Chunks)
	}
	return json.Marshal(c.Text)
}

// UnmarshalJSON decodes a string, an array of chunks, or null (the empty text).
func (c *Content) UnmarshalJSON(data []byte) error {
	*c = Content{}
	trimmed := bytes.TrimSpace(data)
	switch {
	case len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")):
		return nil
	case trimmed[0] == '"':
		return json.Unmarshal(trimmed, &c.Text)
	case trimmed[0] == '[':
		chunks, err := decodeChunks(trimmed)
		if err != nil {
			return err
		}
		c.Chunks = chunks
		return nil
	}
	return fmt.Errorf("mistral: content is neither a string nor a list of chunks")
}

// ContentChunk is one chunk of a message content (Python `ContentChunk` union). Chunks the client does not know
// decode as [*UnknownChunk].
type ContentChunk interface {
	ChunkType() string
	isContentChunk()
}

// TextChunk is a text chunk.
type TextChunk struct {
	Text string `json:"text"`
}

// ImageURLChunk is an image given by URL or data URL. Detail is "low", "auto" or "high", empty for the default.
type ImageURLChunk struct {
	URL    string
	Detail string
}

// DocumentURLChunk is a document given by URL or data URL.
type DocumentURLChunk struct {
	DocumentURL  string `json:"document_url"`
	DocumentName string `json:"document_name,omitempty"`
}

// FileChunk references a file uploaded to the Files API.
type FileChunk struct {
	FileID string `json:"file_id"`
}

// ReferenceChunk cites references by ID.
type ReferenceChunk struct {
	ReferenceIDs []any `json:"reference_ids"`
}

// AudioChunk is base64 input audio.
type AudioChunk struct {
	InputAudio string `json:"input_audio"`
}

// ThinkChunk is a reasoning chunk. Closed is nil for the server default (closed).
type ThinkChunk struct {
	Thinking  []ContentChunk
	Signature string
	Closed    *bool
}

// UnknownChunk keeps a chunk of a type the client does not know, as received.
type UnknownChunk struct {
	Type string
	Raw  json.RawMessage
}

func (*TextChunk) ChunkType() string        { return "text" }
func (*ImageURLChunk) ChunkType() string    { return "image_url" }
func (*DocumentURLChunk) ChunkType() string { return "document_url" }
func (*FileChunk) ChunkType() string        { return "file" }
func (*ReferenceChunk) ChunkType() string   { return "reference" }
func (*AudioChunk) ChunkType() string       { return "input_audio" }
func (*ThinkChunk) ChunkType() string       { return "thinking" }
func (u *UnknownChunk) ChunkType() string   { return u.Type }

func (*TextChunk) isContentChunk()        {}
func (*ImageURLChunk) isContentChunk()    {}
func (*DocumentURLChunk) isContentChunk() {}
func (*FileChunk) isContentChunk()        {}
func (*ReferenceChunk) isContentChunk()   {}
func (*AudioChunk) isContentChunk()       {}
func (*ThinkChunk) isContentChunk()       {}
func (*UnknownChunk) isContentChunk()     {}

func marshalTyped(chunkType string, value any) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return nil, err
	}
	fields["type"], _ = json.Marshal(chunkType)
	return json.Marshal(fields)
}

// MarshalJSON encodes the chunk with its type.
func (t *TextChunk) MarshalJSON() ([]byte, error) {
	type plain TextChunk
	return marshalTyped(t.ChunkType(), (*plain)(t))
}

// MarshalJSON encodes the image as a URL string, or an object when a detail is set.
func (i *ImageURLChunk) MarshalJSON() ([]byte, error) {
	var imageURL any = i.URL
	if i.Detail != "" {
		imageURL = map[string]string{"url": i.URL, "detail": i.Detail}
	}
	return json.Marshal(map[string]any{"type": i.ChunkType(), "image_url": imageURL})
}

// UnmarshalJSON decodes an image URL given as a string or as an object.
func (i *ImageURLChunk) UnmarshalJSON(data []byte) error {
	var wire struct {
		ImageURL json.RawMessage `json:"image_url"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*i = ImageURLChunk{}
	if len(wire.ImageURL) > 0 && wire.ImageURL[0] == '"' {
		return json.Unmarshal(wire.ImageURL, &i.URL)
	}
	var object struct {
		URL    string `json:"url"`
		Detail string `json:"detail"`
	}
	if len(wire.ImageURL) > 0 {
		if err := json.Unmarshal(wire.ImageURL, &object); err != nil {
			return err
		}
	}
	i.URL, i.Detail = object.URL, object.Detail
	return nil
}

// MarshalJSON encodes the chunk with its type.
func (d *DocumentURLChunk) MarshalJSON() ([]byte, error) {
	type plain DocumentURLChunk
	return marshalTyped(d.ChunkType(), (*plain)(d))
}

// MarshalJSON encodes the chunk with its type.
func (f *FileChunk) MarshalJSON() ([]byte, error) {
	type plain FileChunk
	return marshalTyped(f.ChunkType(), (*plain)(f))
}

// MarshalJSON encodes the chunk with its type.
func (r *ReferenceChunk) MarshalJSON() ([]byte, error) {
	type plain ReferenceChunk
	return marshalTyped(r.ChunkType(), (*plain)(r))
}

// MarshalJSON encodes the chunk with its type.
func (a *AudioChunk) MarshalJSON() ([]byte, error) {
	type plain AudioChunk
	return marshalTyped(a.ChunkType(), (*plain)(a))
}

type thinkWire struct {
	Type      string          `json:"type"`
	Thinking  json.RawMessage `json:"thinking"`
	Signature string          `json:"signature,omitempty"`
	Closed    *bool           `json:"closed,omitempty"`
}

// MarshalJSON encodes the chunk with its type.
func (t *ThinkChunk) MarshalJSON() ([]byte, error) {
	thinking := t.Thinking
	if thinking == nil {
		thinking = []ContentChunk{}
	}
	encoded, err := json.Marshal(thinking)
	if err != nil {
		return nil, err
	}
	return json.Marshal(thinkWire{Type: t.ChunkType(), Thinking: encoded, Signature: t.Signature, Closed: t.Closed})
}

// UnmarshalJSON decodes the nested thinking chunks.
func (t *ThinkChunk) UnmarshalJSON(data []byte) error {
	var wire thinkWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*t = ThinkChunk{Signature: wire.Signature, Closed: wire.Closed}
	trimmed := bytes.TrimSpace(wire.Thinking)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return err
		}
		t.Thinking = []ContentChunk{&TextChunk{Text: text}}
		return nil
	}
	chunks, err := decodeChunks(trimmed)
	if err != nil {
		return err
	}
	t.Thinking = chunks
	return nil
}

// MarshalJSON returns the chunk as received.
func (u *UnknownChunk) MarshalJSON() ([]byte, error) {
	if len(u.Raw) == 0 {
		return json.Marshal(map[string]string{"type": u.Type})
	}
	return u.Raw, nil
}

func decodeChunks(data []byte) ([]ContentChunk, error) {
	var raws []json.RawMessage
	if err := json.Unmarshal(data, &raws); err != nil {
		return nil, err
	}
	chunks := make([]ContentChunk, 0, len(raws))
	for _, raw := range raws {
		chunk, err := decodeChunk(raw)
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, chunk)
	}
	return chunks, nil
}

func decodeChunk(raw json.RawMessage) (ContentChunk, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, err
	}
	var chunk ContentChunk
	switch head.Type {
	case "text":
		chunk = &TextChunk{}
	case "image_url":
		chunk = &ImageURLChunk{}
	case "document_url":
		chunk = &DocumentURLChunk{}
	case "file":
		chunk = &FileChunk{}
	case "reference":
		chunk = &ReferenceChunk{}
	case "input_audio":
		chunk = &AudioChunk{}
	case "thinking":
		chunk = &ThinkChunk{}
	default:
		return &UnknownChunk{Type: head.Type, Raw: append(json.RawMessage(nil), raw...)}, nil
	}
	if err := json.Unmarshal(raw, chunk); err != nil {
		return nil, fmt.Errorf("mistral: decode %s chunk: %w", head.Type, err)
	}
	return chunk, nil
}
