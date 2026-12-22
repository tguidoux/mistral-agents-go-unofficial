package mistral

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// File purposes.
const (
	FilePurposeFineTune      = "fine-tune"
	FilePurposeBatch         = "batch"
	FilePurposeOCR           = "ocr"
	FilePurposeAgenticSafety = "agentic_safety"
	FileVisibilityWorkspace  = "workspace"
	FileVisibilityUser       = "user"
	defaultUploadContentType = "application/octet-stream"
)

// File describes a file of the Files API (Python `UploadFileOut` / `RetrieveFileOut`).
type File struct {
	ID         string  `json:"id"`
	Object     string  `json:"object"`
	Bytes      *int64  `json:"bytes"`
	CreatedAt  int64   `json:"created_at"`
	ExpiresAt  *int64  `json:"expires_at,omitempty"`
	Filename   string  `json:"filename"`
	Purpose    string  `json:"purpose"`
	SampleType string  `json:"sample_type,omitempty"`
	Source     string  `json:"source,omitempty"`
	NumLines   *int    `json:"num_lines,omitempty"`
	MimeType   *string `json:"mimetype,omitempty"`
	Signature  *string `json:"signature,omitempty"`
	Visibility string  `json:"visibility,omitempty"`
	Deleted    bool    `json:"deleted,omitempty"`
}

// FileList is a page of files.
type FileList struct {
	Object string `json:"object"`
	Data   []File `json:"data"`
	Total  *int   `json:"total,omitempty"`
}

// DeletedFile is the answer of a file deletion.
type DeletedFile struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Deleted bool   `json:"deleted"`
}

// FileUpload is a file to upload. Content is read once per attempt through Open, so a failed attempt can be
// resent; use [BytesUpload] for in-memory content.
type FileUpload struct {
	Filename    string
	ContentType string
	Open        func() (io.ReadCloser, error)
	Purpose     string
	Visibility  string
	// Expiry is the lifetime of the file, in hours; zero for the server default.
	Expiry int
}

// BytesUpload returns an upload of in-memory content.
func BytesUpload(filename string, content []byte) FileUpload {
	return FileUpload{Filename: filename, Open: func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(content)), nil
	}}
}

// UploadFile uploads a file as multipart/form-data (POST /v1/files).
func (c *Client) UploadFile(ctx context.Context, upload FileUpload, opts ...RequestOption) (*File, error) {
	if upload.Open == nil {
		return nil, fmt.Errorf("mistral: upload %q has no content", upload.Filename)
	}
	if upload.Filename == "" {
		return nil, fmt.Errorf("mistral: upload has no filename")
	}
	writer := multipart.NewWriter(nil)
	boundary := writer.Boundary()
	newBody := func() (io.Reader, error) {
		content, err := upload.Open()
		if err != nil {
			return nil, err
		}
		return multipartBody(boundary, upload, content), nil
	}
	opts = append([]RequestOption{WithRawBody("multipart/form-data; boundary="+boundary, newBody)}, opts...)
	var file File
	if err := c.Do(ctx, http.MethodPost, "/v1/files", nil, &file, opts...); err != nil {
		return nil, err
	}
	return &file, nil
}

// multipartBody streams the form through a pipe, closing content once written.
func multipartBody(boundary string, upload FileUpload, content io.ReadCloser) io.Reader {
	reader, pipe := io.Pipe()
	go func() {
		defer content.Close()
		writer := multipart.NewWriter(pipe)
		_ = writer.SetBoundary(boundary)
		err := writeMultipart(writer, upload, content)
		if err == nil {
			err = writer.Close()
		}
		pipe.CloseWithError(err)
	}()
	return reader
}

func writeMultipart(writer *multipart.Writer, upload FileUpload, content io.Reader) error {
	if upload.Purpose != "" {
		if err := writer.WriteField("purpose", upload.Purpose); err != nil {
			return err
		}
	}
	if upload.Visibility != "" {
		if err := writer.WriteField("visibility", upload.Visibility); err != nil {
			return err
		}
	}
	if upload.Expiry > 0 {
		if err := writer.WriteField("expiry", strconv.Itoa(upload.Expiry)); err != nil {
			return err
		}
	}
	contentType := upload.ContentType
	if contentType == "" {
		contentType = defaultUploadContentType
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name="file"; filename="%s"`, escapeQuotes(upload.Filename)))
	header.Set("Content-Type", contentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(part, content)
	return err
}

var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"")

func escapeQuotes(s string) string { return quoteEscaper.Replace(s) }

// ListFilesParams filters [Client.ListFiles]; zero fields are not sent.
type ListFilesParams struct {
	Page     *int
	PageSize *int
	Purpose  string
	Search   string
}

// ListFiles lists files (GET /v1/files).
func (c *Client) ListFiles(ctx context.Context, params ListFilesParams, opts ...RequestOption) (*FileList, error) {
	query := url.Values{}
	if params.Page != nil {
		query.Set("page", strconv.Itoa(*params.Page))
	}
	if params.PageSize != nil {
		query.Set("page_size", strconv.Itoa(*params.PageSize))
	}
	if params.Purpose != "" {
		query.Set("purpose", params.Purpose)
	}
	if params.Search != "" {
		query.Set("search", params.Search)
	}
	var list FileList
	opts = append([]RequestOption{WithQueryValues(query)}, opts...)
	if err := c.Do(ctx, http.MethodGet, "/v1/files", nil, &list, opts...); err != nil {
		return nil, err
	}
	return &list, nil
}

// RetrieveFile returns a file's metadata (GET /v1/files/{file_id}).
func (c *Client) RetrieveFile(ctx context.Context, fileID string, opts ...RequestOption) (*File, error) {
	var file File
	if err := c.Do(ctx, http.MethodGet, "/v1/files/"+PathEscape(fileID), nil, &file, opts...); err != nil {
		return nil, err
	}
	return &file, nil
}

// DownloadFile returns a file's content (GET /v1/files/{file_id}/content); the caller closes it.
func (c *Client) DownloadFile(ctx context.Context, fileID string, opts ...RequestOption) (io.ReadCloser, error) {
	opts = append([]RequestOption{WithAccept("application/octet-stream")}, opts...)
	resp, err := c.Send(ctx, http.MethodGet, "/v1/files/"+PathEscape(fileID)+"/content", opts...)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// SignedURL is a temporary download URL of a file.
type SignedURL struct {
	URL string `json:"url"`
}

// GetSignedURL returns a signed download URL valid for expiry, rounded up to whole hours (GET
// /v1/files/{file_id}/url). A zero expiry uses the server default (24h).
func (c *Client) GetSignedURL(ctx context.Context, fileID string, expiry time.Duration, opts ...RequestOption) (*SignedURL, error) {
	if expiry > 0 {
		hours := int((expiry + time.Hour - 1) / time.Hour)
		opts = append([]RequestOption{WithQuery("expiry", strconv.Itoa(hours))}, opts...)
	}
	var signed SignedURL
	if err := c.Do(ctx, http.MethodGet, "/v1/files/"+PathEscape(fileID)+"/url", nil, &signed, opts...); err != nil {
		return nil, err
	}
	return &signed, nil
}

// DeleteFile deletes a file (DELETE /v1/files/{file_id}).
func (c *Client) DeleteFile(ctx context.Context, fileID string, opts ...RequestOption) (*DeletedFile, error) {
	var deleted DeletedFile
	if err := c.Do(ctx, http.MethodDelete, "/v1/files/"+PathEscape(fileID), nil, &deleted, opts...); err != nil {
		return nil, err
	}
	return &deleted, nil
}

// PathEscape escapes one path segment, so an identifier can never change the request path.
func PathEscape(segment string) string { return url.PathEscape(segment) }
