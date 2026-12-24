package agents

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Content blocks mirror the session protocol's content (mistralai-vibe-harness app_server.session.models.content),
// with its camelCase wire names.

// ContentBlock is one block of a message or a tool result: TextContentBlock, ImageContentBlock, AudioContentBlock,
// ResourceLinkContentBlock, EmbeddedResourceContentBlock, or UnknownContentBlock for a type this SDK version does
// not know.
type ContentBlock interface {
	// BlockType is the block's wire "type".
	BlockType() string
	contentBlock()
}

// ContentAnnotations are hints about a content block for the client.
type ContentAnnotations struct {
	// Audience is who the block is for: "user" or "assistant".
	Audience []string `json:"audience,omitempty"`
	// Priority is how much the block matters, between 0 and 1.
	Priority *float64 `json:"priority,omitempty"`
	// LastModified is when the content last changed, as an ISO 8601 timestamp.
	LastModified *string `json:"lastModified,omitempty"`
}

// refusal is why a session refuses the annotations, or empty.
func (a *ContentAnnotations) refusal() string {
	if a == nil {
		return ""
	}
	for _, audience := range a.Audience {
		if audience != "user" && audience != "assistant" {
			return fmt.Sprintf("content audience %s is not supported", pyfmt.Repr(audience))
		}
	}
	if a.Priority != nil && (*a.Priority < 0 || *a.Priority > 1) {
		return fmt.Sprintf("content priority %s is not between 0 and 1", pyfmt.FormatG(*a.Priority))
	}
	return ""
}

// BlockMeta holds the fields every content block has.
type BlockMeta struct {
	Annotations *ContentAnnotations `json:"annotations,omitempty"`
	// Meta is metadata for your client, as MCP _meta. The model never sees it.
	Meta map[string]json.RawMessage `json:"meta,omitempty"`
}

// TextContentBlock is text.
type TextContentBlock struct {
	Text string `json:"text"`
	BlockMeta
}

// ImageContentBlock is an image, by URI: an https URL or a data: URI.
type ImageContentBlock struct {
	URI       string  `json:"uri"`
	MediaType *string `json:"mediaType,omitempty"`
	AltText   *string `json:"altText,omitempty"`
	BlockMeta
}

// AudioContentBlock is audio, by URI. A session does not take audio in a message yet.
type AudioContentBlock struct {
	URI       string  `json:"uri"`
	MediaType *string `json:"mediaType,omitempty"`
	BlockMeta
}

// ResourceLinkContentBlock links a resource the model can read, such as an uploaded file.
type ResourceLinkContentBlock struct {
	URI         string  `json:"uri"`
	Name        *string `json:"name,omitempty"`
	Title       *string `json:"title,omitempty"`
	Description *string `json:"description,omitempty"`
	MediaType   *string `json:"mediaType,omitempty"`
	Size        *int64  `json:"size,omitempty"`
	BlockMeta
}

// EmbeddedResourceContentBlock embeds a resource: exactly one of Text or Blob (base64).
type EmbeddedResourceContentBlock struct {
	URI       string  `json:"uri"`
	MediaType *string `json:"mediaType,omitempty"`
	Text      *string `json:"text,omitempty"`
	Blob      *string `json:"blob,omitempty"`
	BlockMeta
}

// UnknownContentBlock is a block whose type this SDK version does not know. It writes back the object it was
// read from.
type UnknownContentBlock struct {
	Type string
	Raw  map[string]json.RawMessage
}

// The content block types.
const (
	blockText             = "text"
	blockImage            = "image"
	blockAudio            = "audio"
	blockResourceLink     = "resource_link"
	blockEmbeddedResource = "embedded_resource"
)

func (TextContentBlock) BlockType() string             { return blockText }
func (ImageContentBlock) BlockType() string            { return blockImage }
func (AudioContentBlock) BlockType() string            { return blockAudio }
func (ResourceLinkContentBlock) BlockType() string     { return blockResourceLink }
func (EmbeddedResourceContentBlock) BlockType() string { return blockEmbeddedResource }
func (b UnknownContentBlock) BlockType() string        { return b.Type }

func (TextContentBlock) contentBlock()             {}
func (ImageContentBlock) contentBlock()            {}
func (AudioContentBlock) contentBlock()            {}
func (ResourceLinkContentBlock) contentBlock()     {}
func (EmbeddedResourceContentBlock) contentBlock() {}
func (UnknownContentBlock) contentBlock()          {}

// MarshalJSON writes the block with its "type".
func (b TextContentBlock) MarshalJSON() ([]byte, error) {
	type plain TextContentBlock
	return marshalTagged("type", blockText, plain(b))
}

// MarshalJSON writes the block with its "type".
func (b ImageContentBlock) MarshalJSON() ([]byte, error) {
	type plain ImageContentBlock
	return marshalTagged("type", blockImage, plain(b))
}

// MarshalJSON writes the block with its "type".
func (b AudioContentBlock) MarshalJSON() ([]byte, error) {
	type plain AudioContentBlock
	return marshalTagged("type", blockAudio, plain(b))
}

// MarshalJSON writes the block with its "type".
func (b ResourceLinkContentBlock) MarshalJSON() ([]byte, error) {
	type plain ResourceLinkContentBlock
	return marshalTagged("type", blockResourceLink, plain(b))
}

// MarshalJSON writes the block with its "type".
func (b EmbeddedResourceContentBlock) MarshalJSON() ([]byte, error) {
	type plain EmbeddedResourceContentBlock
	return marshalTagged("type", blockEmbeddedResource, plain(b))
}

// MarshalJSON writes back the object the block was read from.
func (b UnknownContentBlock) MarshalJSON() ([]byte, error) {
	return marshalUnknown("type", b.Type, b.Raw)
}

func marshalUnknown(key, tag string, raw map[string]json.RawMessage) ([]byte, error) {
	fields := unknownObject(raw).clone()
	encoded, err := json.Marshal(tag)
	if err != nil {
		return nil, err
	}
	fields[key] = encoded
	return json.Marshal(fields)
}

// Validate checks the block as the session protocol does.
func (b EmbeddedResourceContentBlock) Validate() error {
	if (b.Text == nil) == (b.Blob == nil) {
		return NewSdkError("Embedded resources require exactly one of text or blob")
	}
	return nil
}

// DecodeContentBlock reads one content block, an UnknownContentBlock for a type this SDK version does not know.
func DecodeContentBlock(data []byte) (ContentBlock, error) {
	tag, ok, err := readTag(data, "type")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("content block has no type")
	}
	switch tag {
	case blockText:
		return decodeBlock[TextContentBlock](data)
	case blockImage:
		return decodeBlock[ImageContentBlock](data)
	case blockAudio:
		return decodeBlock[AudioContentBlock](data)
	case blockResourceLink:
		return decodeBlock[ResourceLinkContentBlock](data)
	case blockEmbeddedResource:
		block, err := decodeBlock[EmbeddedResourceContentBlock](data)
		if err != nil {
			return nil, err
		}
		if err := block.(EmbeddedResourceContentBlock).Validate(); err != nil {
			return nil, err
		}
		return block, nil
	}
	raw, err := rawObject(data)
	if err != nil {
		return nil, err
	}
	delete(raw, "type")
	return UnknownContentBlock{Type: tag, Raw: raw}, nil
}

func decodeBlock[T ContentBlock](data []byte) (ContentBlock, error) {
	value, err := decodeAs[T](data)
	if err != nil {
		return nil, err
	}
	return *value, nil
}

// ContentBlocks is a list of content blocks that decodes each block by its type.
type ContentBlocks []ContentBlock

// UnmarshalJSON decodes each block by its type.
func (c *ContentBlocks) UnmarshalJSON(data []byte) error {
	blocks, err := decodeList(data, DecodeContentBlock)
	if err != nil {
		return err
	}
	*c = blocks
	return nil
}

// Text joins the text of the text blocks.
func (c ContentBlocks) Text() string {
	var b strings.Builder
	for _, block := range c {
		if text, ok := block.(TextContentBlock); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}

// TextBlock returns a text content block.
func TextBlock(text string) TextContentBlock { return TextContentBlock{Text: text} }

// MaxMediaBase64Chars is the longest base64 a media block may carry.
const MaxMediaBase64Chars = 10_000_000

var imageSignatures = []struct {
	prefix    []byte
	mediaType string
}{
	{[]byte("\x89PNG\r\n\x1a\n"), "image/png"},
	{[]byte("\xff\xd8\xff"), "image/jpeg"},
	{[]byte("GIF87a"), "image/gif"},
	{[]byte("GIF89a"), "image/gif"},
}

// SniffImageMediaType tells the image type from its first bytes: PNG, JPEG, GIF or WebP, and "" otherwise.
func SniffImageMediaType(data []byte) string {
	for _, signature := range imageSignatures {
		if bytes.HasPrefix(data, signature.prefix) {
			return signature.mediaType
		}
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	return ""
}

// ImageFromBytes returns an image block with data inline as a data: URI. An empty mediaType is told from the
// bytes.
func ImageFromBytes(data []byte, mediaType, altText string) (ImageContentBlock, error) {
	if mediaType == "" {
		mediaType = SniffImageMediaType(data)
		if mediaType == "" {
			return ImageContentBlock{}, NewSdkError("cannot tell the image type from its bytes; pass media_type")
		}
	}
	block := ImageContentBlock{
		URI:       "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data),
		MediaType: &mediaType,
	}
	if altText != "" {
		block.AltText = &altText
	}
	return block, nil
}

// The refusals of a message's content.
const (
	audioNotSupported = "audio content is not supported yet"
	svgNotSupported   = "SVG images are not supported; send a PNG, JPEG, GIF or WebP image instead"
	emptyMessage      = "Turn messages must contain at least one content block"
)

// UserText returns the content of a text message, as the Python SDK makes of a str message.
func UserText(text string) ContentBlocks { return ContentBlocks{TextBlock(text)} }

// CheckUserContent returns the blocks of a user message as a session takes them, or the error the Python SDK
// raises before it sends the message: UnsupportedAgentFeatureError for a block the session cannot take, and
// SdkError for a message without content.
func CheckUserContent(blocks []ContentBlock) (ContentBlocks, error) {
	kept := make(ContentBlocks, 0, len(blocks))
	for _, block := range blocks {
		if block == nil {
			return nil, NewUnsupportedAgentFeatureError("user_content", "the Session cannot accept NoneType content")
		}
		kept = append(kept, dropRefusedAnnotations(block))
	}
	if err := refuseUnsupportedBlocks(kept, true); err != nil {
		return nil, NewUnsupportedAgentFeatureError("user_content", err.Error())
	}
	for _, block := range kept {
		if text, ok := block.(TextContentBlock); !ok || strings.TrimSpace(text.Text) != "" {
			return kept, nil
		}
	}
	return nil, NewSdkError(emptyMessage)
}

func dropRefusedAnnotations(block ContentBlock) ContentBlock {
	switch b := block.(type) {
	case TextContentBlock:
		if b.Annotations.refusal() != "" {
			b.Annotations = nil
		}
		return b
	case ImageContentBlock:
		if b.Annotations.refusal() != "" {
			b.Annotations = nil
		}
		return b
	case AudioContentBlock:
		if b.Annotations.refusal() != "" {
			b.Annotations = nil
		}
		return b
	case ResourceLinkContentBlock:
		if b.Annotations.refusal() != "" {
			b.Annotations = nil
		}
		return b
	case EmbeddedResourceContentBlock:
		if b.Annotations.refusal() != "" {
			b.Annotations = nil
		}
		return b
	}
	return block
}

// refuseUnsupportedBlocks returns why a session refuses one of blocks, or nil.
func refuseUnsupportedBlocks(blocks []ContentBlock, refuseUnsupportedMedia bool) error {
	for _, block := range blocks {
		var annotations *ContentAnnotations
		switch b := block.(type) {
		case UnknownContentBlock:
			return fmt.Errorf("content block type %s is not supported", pyfmt.Repr(b.Type))
		case AudioContentBlock:
			if refuseUnsupportedMedia {
				return fmt.Errorf("%s", audioNotSupported)
			}
			annotations = b.Annotations
		case ImageContentBlock:
			scheme, _, _ := strings.Cut(b.URI, ";")
			scheme, _, _ = strings.Cut(scheme, ",")
			if refuseUnsupportedMedia && strings.ToLower(scheme) == "data:image/svg+xml" {
				return fmt.Errorf("%s", svgNotSupported)
			}
			annotations = b.Annotations
		case EmbeddedResourceContentBlock:
			if err := b.Validate(); err != nil {
				return err
			}
			annotations = b.Annotations
		case TextContentBlock:
			annotations = b.Annotations
		case ResourceLinkContentBlock:
			annotations = b.Annotations
		}
		if refusal := annotations.refusal(); refusal != "" {
			return fmt.Errorf("%s", refusal)
		}
	}
	return nil
}
