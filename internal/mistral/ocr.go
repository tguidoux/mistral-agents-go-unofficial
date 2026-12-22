package mistral

import (
	"context"
	"encoding/json"
	"net/http"
)

// OCRRequest is the body of POST /v1/ocr (Python `client.ocr.process_async`). Document is a [*DocumentURLChunk],
// [*ImageURLChunk] or [*FileChunk].
type OCRRequest struct {
	Model                    string          `json:"model"`
	Document                 ContentChunk    `json:"document"`
	ID                       string          `json:"id,omitempty"`
	Pages                    []int           `json:"pages,omitempty"`
	IncludeImageBase64       *bool           `json:"include_image_base64,omitempty"`
	ImageLimit               *int            `json:"image_limit,omitempty"`
	ImageMinSize             *int            `json:"image_min_size,omitempty"`
	BBoxAnnotationFormat     *ResponseFormat `json:"bbox_annotation_format,omitempty"`
	DocumentAnnotationFormat *ResponseFormat `json:"document_annotation_format,omitempty"`
	DocumentAnnotationPrompt string          `json:"document_annotation_prompt,omitempty"`
	ExtractHeader            bool            `json:"extract_header,omitempty"`
	ExtractFooter            bool            `json:"extract_footer,omitempty"`
	IncludeBlocks            *bool           `json:"include_blocks,omitempty"`
	TableFormat              string          `json:"table_format,omitempty"`
}

// OCRResponse is the answer of an OCR request.
type OCRResponse struct {
	Model              string       `json:"model"`
	Pages              []OCRPage    `json:"pages"`
	UsageInfo          OCRUsageInfo `json:"usage_info"`
	DocumentAnnotation *string      `json:"document_annotation,omitempty"`
}

// OCRPage is the OCR result of one page.
type OCRPage struct {
	Index      int                `json:"index"`
	Markdown   string             `json:"markdown"`
	Images     []OCRImage         `json:"images"`
	Tables     []OCRTable         `json:"tables,omitempty"`
	Hyperlinks []string           `json:"hyperlinks,omitempty"`
	Header     *string            `json:"header,omitempty"`
	Footer     *string            `json:"footer,omitempty"`
	Dimensions *OCRPageDimensions `json:"dimensions"`
	// Blocks are the page's content blocks, kept as received.
	Blocks []json.RawMessage `json:"blocks,omitempty"`
}

// OCRImage is an image extracted from a page.
type OCRImage struct {
	ID              string  `json:"id"`
	TopLeftX        *int    `json:"top_left_x"`
	TopLeftY        *int    `json:"top_left_y"`
	BottomRightX    *int    `json:"bottom_right_x"`
	BottomRightY    *int    `json:"bottom_right_y"`
	ImageBase64     *string `json:"image_base64,omitempty"`
	ImageAnnotation *string `json:"image_annotation,omitempty"`
}

// OCRTable is a table extracted from a page.
type OCRTable struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Format  string `json:"format"`
}

// OCRPageDimensions is the size of a page's image.
type OCRPageDimensions struct {
	DPI    int `json:"dpi"`
	Height int `json:"height"`
	Width  int `json:"width"`
}

// OCRUsageInfo counts the processed pages.
type OCRUsageInfo struct {
	PagesProcessed int    `json:"pages_processed"`
	DocSizeBytes   *int64 `json:"doc_size_bytes,omitempty"`
}

// OCR runs document OCR (POST /v1/ocr).
func (c *Client) OCR(ctx context.Context, req OCRRequest, opts ...RequestOption) (*OCRResponse, error) {
	var resp OCRResponse
	if err := c.Do(ctx, http.MethodPost, "/v1/ocr", req, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}
