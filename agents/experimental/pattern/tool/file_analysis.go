package tool

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/mistral"
)

// The file analysis tools, analyze_image and ocr_document (Python mistralai.vibe_agents.sdk.resources.file_analysis).
// An uploaded image or PDF reaches the sandbox as bytes the model cannot read as text; each tool reads its file
// through the Session's sandbox and calls Mistral as the session user.

const (
	// AnalyzeImageToolName is the name of analyze_image.
	AnalyzeImageToolName = "analyze_image"
	// AnalyzeImageModel is the vision model analyze_image asks, pinned as the Python SDK's default is.
	AnalyzeImageModel = "mistral-large-4"
	// OCRDocumentToolName is the name of ocr_document.
	OCRDocumentToolName = "ocr_document"
	// OCRDocumentModel is the OCR model ocr_document calls (Mistral OCR 4.1).
	OCRDocumentModel = "mistral-ocr-4-1"

	analyzeImageDescriptionPrefix = "Inspect visual details in a PNG, JPEG, GIF, or WebP image from the sandbox. " +
		"Provide a focused question. For an upload:// link, call materialize_resource first and pass the path it " +
		"returns. "
	// AnalyzeImageDescription is the description of analyze_image for an agent with ocr_document.
	AnalyzeImageDescription = analyzeImageDescriptionPrefix +
		"For PDFs, call ocr_document first and analyze an extracted image."
	// AnalyzeImageDescriptionWithoutOCR is the description for an agent without ocr_document: it names no tool it
	// lacks.
	AnalyzeImageDescriptionWithoutOCR = analyzeImageDescriptionPrefix +
		"It cannot read PDFs: extract a PDF's text with a command in the sandbox instead."
	// OCRDocumentDescription is the description of ocr_document.
	OCRDocumentDescription = "Extract text from a sandbox-readable image or PDF. Always saves the full transcript, " +
		"per-page Markdown, and extracted images in a read-only sandbox folder whose paths the result lists. For an " +
		"upload:// link, call materialize_resource first and pass the path it returns. Use read_file for ordinary " +
		"text files."

	pdfError           = "analyze_image cannot inspect PDFs directly. Call ocr_document first, then analyze an extracted image path."
	pdfErrorWithoutOCR = "analyze_image cannot inspect PDFs. Extract the PDF's text with a command in the sandbox instead."

	analyzeImageSystemPrompt = "Answer the user's question using only visible evidence from the image. " +
		"Be concise, precise, and say when a requested detail is not visible."

	// ocrArtifactNamespace is the sandbox folder the artifacts of one document go under, <namespace>/<sha256>.
	ocrArtifactNamespace = "/tool-results/ocr"
	ocrSectionSeparator  = "\n\n"
)

// ImageAnalysisSettings are the limits of analyze_image (Python ImageAnalysisSettings).
type ImageAnalysisSettings struct {
	TimeoutSeconds   float64
	MaxImageBytes    int
	MaxOutputBytes   int
	MaxTokens        int
	AnswerMaxTokens  int
	MaxQuestionChars int
}

// DefaultImageAnalysisSettings returns the limits analyze_image uses when it is given none.
func DefaultImageAnalysisSettings() ImageAnalysisSettings {
	return ImageAnalysisSettings{TimeoutSeconds: 120, MaxImageBytes: 12 * 1024 * 1024, MaxOutputBytes: 16_000,
		// mistral-large-4 always reasons, and reasoning counts against max_tokens: leave room for it and a 16 KB
		// answer.
		MaxTokens: 4_000,
		// A model the harness's model table says does not reason gets this budget, for a concise answer.
		AnswerMaxTokens: 400, MaxQuestionChars: 8_000}
}

// DocumentOCRSettings are the limits of ocr_document (Python DocumentOCRSettings).
type DocumentOCRSettings struct {
	TimeoutSeconds   float64
	MaxDocumentBytes int
	MaxArtifactBytes int
	MaxOutputBytes   int
	PreviewBytes     int
	MaxManifestBytes int
	MaxPages         int
	MaxImages        int
}

// DefaultDocumentOCRSettings returns the limits ocr_document uses when it is given none.
func DefaultDocumentOCRSettings() DocumentOCRSettings {
	return DocumentOCRSettings{TimeoutSeconds: 120, MaxDocumentBytes: 50_000_000, MaxArtifactBytes: 100_000_000,
		MaxOutputBytes: 64_000, PreviewBytes: 8_000, MaxManifestBytes: 2_000_000, MaxPages: 1_000, MaxImages: 5_000}
}

// AnalyzeImageArgs are the arguments the model gives analyze_image (Python AnalyzeImageArgs).
type AnalyzeImageArgs struct {
	Path     string `json:"path" jsonschema:"description=Image path readable in the sandbox. Relative paths resolve from the workspace.,minLength=1"`
	Question string `json:"question" jsonschema:"description=Focused question about visible content in the image.,minLength=1"`
}

// OCRDocumentArgs are the arguments the model gives ocr_document (Python OCRDocumentArgs).
type OCRDocumentArgs struct {
	Path string `json:"path" jsonschema:"description=Image or PDF path readable in the sandbox. Relative paths resolve from the workspace.,minLength=1"`
}

// FileAnalysisOption configures a file analysis tool.
type FileAnalysisOption func(*fileAnalysisConfig)

type fileAnalysisConfig struct {
	client   *mistral.Client
	settings any
}

// FileAnalysisClient is Go only: the Mistral client the tool calls Mistral with. It defaults to a client of
// MISTRAL_API_KEY or MISTRAL_CLIENT_API_KEY.
func FileAnalysisClient(client *mistral.Client) FileAnalysisOption {
	return func(c *fileAnalysisConfig) { c.client = client }
}

// FileAnalysisImageSettings sets the limits of analyze_image; the defaults for the ones left at zero.
func FileAnalysisImageSettings(settings ImageAnalysisSettings) FileAnalysisOption {
	return func(c *fileAnalysisConfig) { c.settings = settings }
}

// FileAnalysisOCRSettings sets the limits of ocr_document; the defaults for the ones left at zero.
func FileAnalysisOCRSettings(settings DocumentOCRSettings) FileAnalysisOption {
	return func(c *fileAnalysisConfig) { c.settings = settings }
}

// AnalyzeImage answers a question about a PNG, JPEG, GIF or WebP image in the sandbox, with a vision model
// (Python experimental.pattern.tool.analyze_image). Experimental.
//
// Give it to the agent in tools=:
//
//	analyze, err := experimentalTool.AnalyzeImage()
//	agent, err := agents.New(model, agents.WithEnvironment(sandbox), agents.WithTools(analyze))
//
// It works on a deployed or served agent only: agents deploy and agents serve refuse it without a MistralSandbox,
// and the agent runs on behalf of the session user, as whom each call asks mistral-large-4. A failed call returns
// a ToolError, so the model reads what to do next, such as calling ocr_document for a PDF.
func AnalyzeImage(opts ...FileAnalysisOption) (*agents.FuncTool, error) {
	return analyzeImageTool(AnalyzeImageModel, true, opts)
}

// AnalyzeImageTool returns analyze_image asking model; analyze_image itself for AnalyzeImageModel with
// ocr_document. Pass withOCRDocument false for an agent without ocr_document: neither the description nor a PDF's
// error then names it, and both say to extract a PDF's text in the sandbox instead (Python analyze_image_tool).
func AnalyzeImageTool(model string, withOCRDocument bool, opts ...FileAnalysisOption) (*agents.FuncTool, error) {
	if model == "" {
		return nil, agents.NewSdkError("analyze_image needs a model")
	}
	if model == AnalyzeImageModel && withOCRDocument {
		return AnalyzeImage(opts...)
	}
	return analyzeImageTool(model, withOCRDocument, opts)
}

func analyzeImageTool(model string, withOCRDocument bool, opts []FileAnalysisOption) (*agents.FuncTool, error) {
	config, err := newFileAnalysisConfig(opts)
	if err != nil {
		return nil, err
	}
	settings := DefaultImageAnalysisSettings()
	if custom, ok := config.settings.(ImageAnalysisSettings); ok {
		settings = withImageDefaults(custom, settings)
	}
	description := AnalyzeImageDescription
	if !withOCRDocument {
		description = AnalyzeImageDescriptionWithoutOCR
	}
	return agents.NewToolWithContext("analyze_image", func(ctx context.Context, tc *agents.ToolCallbackContext,
		in AnalyzeImageArgs) (string, error) {
		return runAnalyzeImage(ctx, tc, in, model, settings, config.client, withOCRDocument)
	}, agents.ToolDescription(description), agents.ToolAccess(agents.ToolAccessDirect),
		agents.ToolHints(agents.ToolAnnotations{ReadOnlyHint: true}))
}

// OCRDocument extracts the text and images of a PDF or an image in the sandbox with mistral-ocr-4-1 (Python
// experimental.pattern.tool.ocr_document). Experimental.
//
// Give it to the agent in tools=, as AnalyzeImage, with the same requirements. The tool writes the transcript, one
// Markdown file per page and the extracted images into the sandbox, read-only, and returns their paths and a
// preview. The same document again reuses them without a second OCR call.
func OCRDocument(opts ...FileAnalysisOption) (*agents.FuncTool, error) {
	return ocrDocumentTool(OCRDocumentModel, opts)
}

// OCRDocumentTool returns ocr_document calling model; ocr_document itself for OCRDocumentModel (Python
// ocr_document_tool).
func OCRDocumentTool(model string, opts ...FileAnalysisOption) (*agents.FuncTool, error) {
	if model == "" {
		return nil, agents.NewSdkError("ocr_document needs a model")
	}
	if model == OCRDocumentModel {
		return OCRDocument(opts...)
	}
	return ocrDocumentTool(model, opts)
}

func ocrDocumentTool(model string, opts []FileAnalysisOption) (*agents.FuncTool, error) {
	config, err := newFileAnalysisConfig(opts)
	if err != nil {
		return nil, err
	}
	settings := DefaultDocumentOCRSettings()
	if custom, ok := config.settings.(DocumentOCRSettings); ok {
		settings = withOCRDefaults(custom, settings)
	}
	return agents.NewToolWithContext("ocr_document", func(ctx context.Context, tc *agents.ToolCallbackContext,
		in OCRDocumentArgs) (string, error) {
		return runOCRDocument(ctx, tc, in, model, settings, config.client)
	}, agents.ToolDescription(OCRDocumentDescription), agents.ToolAccess(agents.ToolAccessDirect))
}

func newFileAnalysisConfig(opts []FileAnalysisOption) (*fileAnalysisConfig, error) {
	config := &fileAnalysisConfig{}
	for _, opt := range opts {
		opt(config)
	}
	if config.client != nil {
		return config, nil
	}
	key := strings.TrimSpace(os.Getenv(mistral.EnvAPIKey))
	if key == "" {
		key = strings.TrimSpace(os.Getenv(ClientAPIKeyEnv))
	}
	if key == "" {
		return nil, agents.NewToolError(fmt.Sprintf("Image analysis is not configured: set MISTRAL_API_KEY or "+
			"%s.", ClientAPIKeyEnv))
	}
	client, err := mistral.New(mistral.WithAPIKey(key))
	if err != nil {
		// The message names the variable, never the key.
		return nil, agents.NewToolError(fmt.Sprintf("Image analysis is not configured: %v.", err))
	}
	config.client = client
	return config, nil
}

func withImageDefaults(custom, defaults ImageAnalysisSettings) ImageAnalysisSettings {
	if custom.TimeoutSeconds > 0 {
		defaults.TimeoutSeconds = custom.TimeoutSeconds
	}
	if custom.MaxImageBytes > 0 {
		defaults.MaxImageBytes = custom.MaxImageBytes
	}
	if custom.MaxOutputBytes > 0 {
		defaults.MaxOutputBytes = custom.MaxOutputBytes
	}
	if custom.MaxTokens > 0 {
		defaults.MaxTokens = custom.MaxTokens
	}
	if custom.AnswerMaxTokens > 0 {
		defaults.AnswerMaxTokens = custom.AnswerMaxTokens
	}
	if custom.MaxQuestionChars > 0 {
		defaults.MaxQuestionChars = custom.MaxQuestionChars
	}
	return defaults
}

func withOCRDefaults(custom, defaults DocumentOCRSettings) DocumentOCRSettings {
	if custom.TimeoutSeconds > 0 {
		defaults.TimeoutSeconds = custom.TimeoutSeconds
	}
	if custom.MaxDocumentBytes > 0 {
		defaults.MaxDocumentBytes = custom.MaxDocumentBytes
	}
	if custom.MaxArtifactBytes > 0 {
		defaults.MaxArtifactBytes = custom.MaxArtifactBytes
	}
	if custom.MaxOutputBytes > 0 {
		defaults.MaxOutputBytes = custom.MaxOutputBytes
	}
	if custom.PreviewBytes > 0 {
		defaults.PreviewBytes = custom.PreviewBytes
	}
	if custom.MaxManifestBytes > 0 {
		defaults.MaxManifestBytes = custom.MaxManifestBytes
	}
	if custom.MaxPages > 0 {
		defaults.MaxPages = custom.MaxPages
	}
	if custom.MaxImages > 0 {
		defaults.MaxImages = custom.MaxImages
	}
	return defaults
}

// runAnalyzeImage reads the image, asks model, and returns the answer as text of at most MaxOutputBytes.
func runAnalyzeImage(ctx context.Context, tc *agents.ToolCallbackContext, in AnalyzeImageArgs, model string,
	settings ImageAnalysisSettings, client *mistral.Client, withOCRDocument bool) (string, error) {
	workspace, err := requireWorkspace(tc, AnalyzeImageToolName)
	if err != nil {
		return "", err
	}
	question := strings.TrimSpace(in.Question)
	if question == "" {
		return "", agents.NewToolError("analyze_image requires a non-empty question.")
	}
	if len(question) > settings.MaxQuestionChars {
		return "", agents.NewToolError(fmt.Sprintf("analyze_image question exceeds %d characters.", settings.MaxQuestionChars))
	}
	sourcePath, err := normalizeSandboxPath(in.Path, workspace, AnalyzeImageToolName)
	if err != nil {
		return "", err
	}
	content, err := readBounded(ctx, tc, sourcePath, settings.MaxImageBytes, AnalyzeImageToolName,
		fmt.Sprintf("Images larger than %d bytes cannot be analyzed.", settings.MaxImageBytes))
	if err != nil {
		return "", err
	}
	mediaType, err := imageMediaType(content, withOCRDocument)
	if err != nil {
		return "", err
	}
	analysis, err := analyzeImage(ctx, content, mediaType, question, model, settings, client)
	if err != nil {
		return "", err
	}
	return truncateUTF8(fmt.Sprintf("Image analysis for %s:\n\n%s", sourcePath, analysis), settings.MaxOutputBytes), nil
}

// imageMediaType is the type of an image analyze_image reads; a PDF is refused.
func imageMediaType(content []byte, withOCRDocument bool) (string, error) {
	mediaType := SniffMediaType(content)
	switch {
	case mediaType == MediaTypePDF:
		if withOCRDocument {
			return "", agents.NewToolError(pdfError)
		}
		return "", agents.NewToolError(pdfErrorWithoutOCR)
	case mediaType == "":
		return "", agents.NewToolError("analyze_image supports only PNG, JPEG, GIF, and WebP images.")
	}
	return mediaType, nil
}

// analyzeImage sends the image as a data URL and returns the model's answer.
func analyzeImage(ctx context.Context, content []byte, mediaType, question, model string, settings ImageAnalysisSettings,
	client *mistral.Client) (string, error) {
	dataURL := fmt.Sprintf("data:%s;base64,%s", mediaType, base64.StdEncoding.EncodeToString(content))
	maxTokens := settings.MaxTokens
	if !modelMayReason(model) {
		maxTokens = settings.AnswerMaxTokens
	}
	request := mistral.ChatCompletionRequest{
		Model:     model,
		Messages:  []mistral.Message{mistral.SystemMessage(analyzeImageSystemPrompt), mistral.UserChunksMessage(&mistral.ImageURLChunk{URL: dataURL}, &mistral.TextChunk{Text: question})},
		MaxTokens: &maxTokens,
		Metadata: map[string]any{"call_source": "vibe_agents", "call_type": "image_analysis",
			"completion_id": newUUID()},
	}
	if effort := reasoningEffort(model); effort != "" {
		request.ReasoningEffort = effort
	}
	response, err := client.Complete(ctx, request, mistral.WithRequestTimeout(secondsDuration(settings.TimeoutSeconds)))
	if err != nil {
		return "", requestFailure("Image analysis", err)
	}
	return responseText(response)
}

// requestFailure maps a failed Mistral call to the message the model reads: the response body can echo the
// request, so the status is enough for the model to decide.
func requestFailure(what string, err error) error {
	var status *mistral.APIStatusError
	if errors.As(err, &status) {
		return agents.NewToolError(fmt.Sprintf("%s request failed (HTTP %d).", what, status.StatusCode))
	}
	return agents.NewToolError(fmt.Sprintf("%s request failed (%T).", what, err))
}

// responseText is the text of a chat completion's first choice.
func responseText(response *mistral.ChatCompletionResponse) (string, error) {
	if response == nil || len(response.Choices) == 0 {
		return "", agents.NewToolError("Image analysis returned no message.")
	}
	text := strings.TrimSpace(response.Choices[0].Message.Content.String())
	if text == "" {
		return "", agents.NewToolError("Image analysis returned no text.")
	}
	return text, nil
}

// modelMayReason reports whether model may reason, and so counts reasoning against max_tokens. Only a model the
// harness's model table says does not reason gets the answer-only budget: an unknown one may still reason.
func modelMayReason(model string) bool {
	return reasoningEffort(model) != "none"
}

// reasoningEffort is the effort to send model: "low" for mistral-large-4, which always reasons; "none" for a model
// that can stop, such as mistral-medium-3-5; no field for a model without reasoning or one the table does not know.
func reasoningEffort(model string) string {
	switch model {
	case "mistral-large-4":
		return "low"
	case "mistral-medium-3-5", "mistral-medium-latest", "mistral-small-latest":
		return "none"
	}
	return ""
}

// runOCRDocument OCRs the document with model, or reuses its artifacts, and returns their paths and a bounded
// preview.
func runOCRDocument(ctx context.Context, tc *agents.ToolCallbackContext, in OCRDocumentArgs, model string,
	settings DocumentOCRSettings, client *mistral.Client) (string, error) {
	workspace, err := requireWorkspace(tc, OCRDocumentToolName)
	if err != nil {
		return "", err
	}
	sourcePath, err := normalizeSandboxPath(in.Path, workspace, OCRDocumentToolName)
	if err != nil {
		return "", err
	}
	content, err := readBounded(ctx, tc, sourcePath, settings.MaxDocumentBytes, OCRDocumentToolName,
		fmt.Sprintf("Documents larger than %d bytes cannot be processed.", settings.MaxDocumentBytes))
	if err != nil {
		return "", err
	}
	mediaType := SniffMediaType(content)
	if mediaType == "" {
		return "", agents.NewToolError("ocr_document supports only PDF, PNG, JPEG, GIF, and WebP files.")
	}
	digest := sha256.Sum256(content)
	sourceSHA256 := hex.EncodeToString(digest[:])
	artifactRoot := path.Join(ocrArtifactNamespace, sourceSHA256)
	if cached, err := readCachedManifest(ctx, tc, artifactRoot, sourceSHA256, settings); err == nil && cached != nil {
		return formatOCRResult(sourcePath, artifactRoot, *cached, settings), nil
	} else if err != nil {
		return "", err
	}
	response, err := processOCR(ctx, content, mediaType, model, settings, client)
	if err != nil {
		return "", err
	}
	plan, err := prepareArtifacts(artifactRoot, mediaType, response, sourceSHA256, settings)
	if err != nil {
		return "", err
	}
	for _, file := range plan.files {
		if _, err := tc.Sandbox().WriteFile(ctx, path.Join(artifactRoot, file.path), file.content); err != nil {
			return "", agents.NewToolError(fmt.Sprintf(
				"Could not save the OCR results in the sandbox (%T). Call ocr_document again.", err))
		}
	}
	return formatOCRResult(sourcePath, artifactRoot, plan.manifest, settings), nil
}

// processOCR sends the document as a data URL to the OCR API.
func processOCR(ctx context.Context, content []byte, mediaType, model string, settings DocumentOCRSettings,
	client *mistral.Client) (*mistral.OCRResponse, error) {
	dataURL := fmt.Sprintf("data:%s;base64,%s", mediaType, base64.StdEncoding.EncodeToString(content))
	document := mistral.ContentChunk(&mistral.ImageURLChunk{URL: dataURL})
	includeImages := false
	if mediaType == MediaTypePDF {
		document = &mistral.DocumentURLChunk{DocumentURL: dataURL}
		includeImages = true
	}
	response, err := client.OCR(ctx, mistral.OCRRequest{Model: model, Document: document, IncludeImageBase64: &includeImages},
		mistral.WithRequestTimeout(secondsDuration(settings.TimeoutSeconds)))
	if err != nil {
		return nil, requestFailure("OCR", err)
	}
	return response, nil
}

// ocrArtifactImage is one image extracted from a page.
type ocrArtifactImage struct {
	ID     string  `json:"id"`
	Status string  `json:"status"`
	Path   *string `json:"path,omitempty"`
}

// ocrArtifactPage is one page's artifacts.
type ocrArtifactPage struct {
	Index  int                `json:"index"`
	Path   string             `json:"path"`
	Images []ocrArtifactImage `json:"images"`
}

// ocrArtifactManifest describes the artifacts of one document.
type ocrArtifactManifest struct {
	SchemaVersion     int               `json:"schema_version"`
	SourceSHA256      string            `json:"source_sha256"`
	MediaType         string            `json:"media_type"`
	Model             string            `json:"model"`
	TranscriptPath    string            `json:"transcript_path"`
	TranscriptBytes   int               `json:"transcript_bytes"`
	TranscriptSHA256  string            `json:"transcript_sha256"`
	TranscriptPreview string            `json:"transcript_preview"`
	Pages             []ocrArtifactPage `json:"pages"`
}

// ocrArtifactFile is one file to write.
type ocrArtifactFile struct {
	path    string
	content []byte
}

// ocrArtifactPlan is the files of one document's artifacts, with paths relative to root.
type ocrArtifactPlan struct {
	manifest ocrArtifactManifest
	files    []ocrArtifactFile
}

// prepareArtifacts builds the files of one document's artifacts from the OCR response.
func prepareArtifacts(artifactRoot, mediaType string, response *mistral.OCRResponse, sourceSHA256 string,
	settings DocumentOCRSettings) (*ocrArtifactPlan, error) {
	if response == nil || len(response.Pages) == 0 {
		return nil, agents.NewToolError("OCR returned no pages.")
	}
	if len(response.Pages) > settings.MaxPages {
		return nil, agents.NewToolError(fmt.Sprintf("OCR returned more than max_pages=%d.", settings.MaxPages))
	}
	imageCount := 0
	for _, page := range response.Pages {
		imageCount += len(page.Images)
	}
	if imageCount > settings.MaxImages {
		return nil, agents.NewToolError(fmt.Sprintf("OCR returned more than max_images=%d.", settings.MaxImages))
	}
	pages := append([]mistral.OCRPage(nil), response.Pages...)
	sort.SliceStable(pages, func(i, j int) bool { return pages[i].Index < pages[j].Index })
	var pageFiles, imageFiles []ocrArtifactFile
	var artifactPages []ocrArtifactPage
	var pageContents []string
	artifactBytes := 0
	maxArtifactBytes := settings.MaxArtifactBytes
	appendFile := func(files *[]ocrArtifactFile, path string, content []byte) error {
		if artifactBytes+len(content) > maxArtifactBytes {
			return agents.NewToolError(fmt.Sprintf("OCR artifacts exceed max_artifact_bytes=%d.", maxArtifactBytes))
		}
		artifactBytes += len(content)
		*files = append(*files, ocrArtifactFile{path: path, content: content})
		return nil
	}
	for pageNumber, page := range pages {
		pageLabel := fmt.Sprintf("%04d", pageNumber+1)
		var artifactImages []ocrArtifactImage
		replacements := map[string]string{}
		for imageNumber, image := range page.Images {
			if image.ImageBase64 == nil || *image.ImageBase64 == "" {
				artifactImages = append(artifactImages, ocrArtifactImage{ID: image.ID, Status: "unavailable"})
				replacements[image.ID] = fmt.Sprintf("[Extracted image unavailable: %s]", image.ID)
				continue
			}
			imageBytes, err := decodeExtractedImage(*image.ImageBase64, pageNumber+1, imageNumber+1,
				maxArtifactBytes-artifactBytes)
			if err != nil {
				return nil, err
			}
			extension, err := imageExtension(imageBytes)
			if err != nil {
				return nil, err
			}
			relativePath := fmt.Sprintf("images/page-%s-image-%04d.%s", pageLabel, imageNumber+1, extension)
			imagePath := path.Join(artifactRoot, relativePath)
			artifactImages = append(artifactImages, ocrArtifactImage{ID: image.ID, Status: "available", Path: &imagePath})
			replacements[image.ID] = fmt.Sprintf("[Extracted image: %s]", imagePath)
			if err := appendFile(&imageFiles, relativePath, imageBytes); err != nil {
				return nil, err
			}
		}
		pageContent := formatPageMarkdown(page.Markdown, pageNumber+1, replacements)
		relativePagePath := fmt.Sprintf("pages/page-%s.md", pageLabel)
		pageContents = append(pageContents, pageContent)
		if err := appendFile(&pageFiles, relativePagePath, []byte(pageContent)); err != nil {
			return nil, err
		}
		artifactPages = append(artifactPages, ocrArtifactPage{Index: page.Index, Path: path.Join(artifactRoot, relativePagePath),
			Images: artifactImages})
	}
	transcript := strings.Join(pageContents, "\n\n")
	transcriptBytes := []byte(transcript)
	transcriptDigest := sha256.Sum256(transcriptBytes)
	manifest := ocrArtifactManifest{
		SchemaVersion: 1, SourceSHA256: sourceSHA256, MediaType: mediaType, Model: response.Model,
		TranscriptPath: path.Join(artifactRoot, "transcript.md"), TranscriptBytes: len(transcriptBytes),
		TranscriptSHA256:  hex.EncodeToString(transcriptDigest[:]),
		TranscriptPreview: truncateUTF8(transcript, settings.MaxOutputBytes), Pages: artifactPages,
	}
	manifestContent, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, agents.NewToolError("OCR manifest cannot be encoded.")
	}
	// A later call reads the manifest with this limit: a larger one could never be reused.
	if len(manifestContent) > settings.MaxManifestBytes {
		return nil, agents.NewToolError(fmt.Sprintf("OCR manifest exceeds max_manifest_bytes=%d.", settings.MaxManifestBytes))
	}
	files := append(pageFiles, imageFiles...)
	if err := appendFile(&files, "transcript.md", transcriptBytes); err != nil {
		return nil, err
	}
	if err := appendFile(&files, "manifest.json", manifestContent); err != nil {
		return nil, err
	}
	return &ocrArtifactPlan{manifest: manifest, files: files}, nil
}

// formatPageMarkdown is one page's Markdown, with its images replaced by their artifact paths.
func formatPageMarkdown(markdown string, pageNumber int, replacements map[string]string) string {
	content := markdown
	for imageID, replacement := range replacements {
		content = strings.ReplaceAll(content, fmt.Sprintf("![%s](%s)", imageID, imageID), replacement)
	}
	return fmt.Sprintf("--- Page %d ---\n\n%s", pageNumber, content)
}

// decodeExtractedImage decodes an image the OCR API extracted, as bytes.
func decodeExtractedImage(encoded string, pageNumber, imageNumber, maxBytes int) ([]byte, error) {
	if strings.HasPrefix(encoded, "data:") {
		header, rest, found := strings.Cut(encoded, ",")
		if !found || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") {
			return nil, agents.NewToolError(fmt.Sprintf(
				"OCR returned an invalid extracted image on page %d, image %d.", pageNumber, imageNumber))
		}
		encoded = rest
	}
	if len(encoded) > ((maxBytes+2)/3)*4 {
		return nil, agents.NewToolError(fmt.Sprintf("OCR artifacts exceed max_artifact_bytes on page %d, image %d.",
			pageNumber, imageNumber))
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, agents.NewToolError(fmt.Sprintf(
			"OCR returned invalid extracted image Base64 on page %d, image %d.", pageNumber, imageNumber))
	}
	return decoded, nil
}

// imageExtension is the file extension of an extracted image.
func imageExtension(content []byte) (string, error) {
	switch SniffMediaType(content) {
	case MediaTypePNG:
		return "png", nil
	case MediaTypeJPEG:
		return "jpg", nil
	case MediaTypeGIF:
		return "gif", nil
	case MediaTypeWEBP:
		return "webp", nil
	}
	return "", agents.NewToolError("OCR returned an extracted image with an unsupported format.")
}

// readCachedManifest is the manifest of complete, unchanged artifacts of this document, or nil to OCR it again.
// Only a missing or invalid cache is a miss: any other read failure fails the call, so a transient error never
// pays for a second OCR.
func readCachedManifest(ctx context.Context, tc *agents.ToolCallbackContext, artifactRoot, sourceSHA256 string,
	settings DocumentOCRSettings) (*ocrArtifactManifest, error) {
	manifestContent, err := tc.Sandbox().ReadFile(ctx, path.Join(artifactRoot, "manifest.json"), settings.MaxManifestBytes)
	if err != nil {
		return nil, nil
	}
	var manifest ocrArtifactManifest
	if json.Unmarshal(manifestContent, &manifest) != nil {
		return nil, nil
	}
	if !validManifestPaths(manifest, artifactRoot) {
		return nil, nil
	}
	transcript, err := tc.Sandbox().ReadFile(ctx, manifest.TranscriptPath, settings.MaxArtifactBytes)
	if err != nil {
		return nil, nil
	}
	if manifest.SourceSHA256 != sourceSHA256 {
		return nil, nil
	}
	digest := sha256.Sum256(transcript)
	if len(transcript) != manifest.TranscriptBytes || hex.EncodeToString(digest[:]) != manifest.TranscriptSHA256 {
		return nil, nil
	}
	if manifest.TranscriptPreview != truncateUTF8(string(transcript), settings.MaxOutputBytes) {
		return nil, nil
	}
	return &manifest, nil
}

// validManifestPaths checks that a cached manifest's paths stay under its artifact directory.
func validManifestPaths(manifest ocrArtifactManifest, artifactRoot string) bool {
	if len(manifest.Pages) == 0 || manifest.TranscriptPath != path.Join(artifactRoot, "transcript.md") {
		return false
	}
	pagesRoot, imagesRoot := path.Join(artifactRoot, "pages"), path.Join(artifactRoot, "images")
	for _, page := range manifest.Pages {
		if !isChildPath(page.Path, pagesRoot) {
			return false
		}
		for _, image := range page.Images {
			if image.Path != nil && !isChildPath(*image.Path, imagesRoot) {
				return false
			}
		}
	}
	return true
}

// isChildPath reports whether p is a normalized path strictly under root.
func isChildPath(p, root string) bool {
	return path.Clean(p) == p && strings.HasPrefix(p, root+"/")
}

// formatOCRResult is the receipt the model reads: the artifact paths and a bounded preview.
func formatOCRResult(sourcePath, artifactRoot string, manifest ocrArtifactManifest, settings DocumentOCRSettings) string {
	pagesDirectory := path.Join(artifactRoot, "pages")
	imagesDirectory := path.Join(artifactRoot, "images")
	manifestPath := path.Join(artifactRoot, "manifest.json")
	imageCount := 0
	for _, page := range manifest.Pages {
		for _, image := range page.Images {
			if image.Status == "available" {
				imageCount++
			}
		}
	}
	receiptLines := []string{
		fmt.Sprintf("OCR completed for %s.", sourcePath),
		fmt.Sprintf("- Pages: %d (%s)", len(manifest.Pages), pagesDirectory),
		fmt.Sprintf("- Extracted images: %d", imageCount),
	}
	if imageCount > 0 {
		receiptLines = append(receiptLines, fmt.Sprintf("- Images: %s", imagesDirectory))
	}
	receiptLines = append(receiptLines,
		fmt.Sprintf("- Transcript: %s", manifest.TranscriptPath),
		fmt.Sprintf("- Manifest: %s", manifestPath),
	)
	receipt := strings.Join(receiptLines, "\n")
	availableBytes := max(0, settings.MaxOutputBytes-len(receipt)-len(ocrSectionSeparator))
	if manifest.TranscriptBytes <= availableBytes {
		return truncateUTF8(receipt+ocrSectionSeparator+manifest.TranscriptPreview, settings.MaxOutputBytes)
	}
	instructions := "The OCR transcript is large. Search the pages directory with grep, or call read_file on an " +
		"individual page."
	envelopeBytes := len(receipt + ocrSectionSeparator + instructions + "\n<truncated-output>\n\n</truncated-output>")
	previewBytes := min(settings.PreviewBytes, max(0, settings.MaxOutputBytes-envelopeBytes))
	preview := truncateUTF8(manifest.TranscriptPreview, previewBytes)
	result := receipt + ocrSectionSeparator + instructions + "\n<truncated-output>\n" + preview + "\n</truncated-output>"
	return truncateUTF8(result, settings.MaxOutputBytes)
}
