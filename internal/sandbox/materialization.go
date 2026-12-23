package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"strings"
	"sync"
)

// File materialization (Python file_materialization.py): lazily resolve immutable file bundles into a sandbox,
// with a completion receipt that proves a cached bundle is complete and unchanged.

// MaterializedFilesResolver is the resolver of a materialized bundle.
const MaterializedFilesResolver = "agents-sdk-materialized-files"

// MaxMaterializationReceiptBytes bounds a completion receipt.
const MaxMaterializationReceiptBytes = 4 * 1024 * 1024

// FileMaterialization is a source and its immutable, relative cache directory within one sandbox namespace.
type FileMaterialization struct {
	Source    FileSource `json:"source"`
	Directory string     `json:"directory"`
}

// Binding is the cache binding of the materialization: the digest of its canonical JSON, source and resolver
// included.
func (m FileMaterialization) Binding() string {
	full, _ := CanonicalJSON(map[string]any{"source": map[string]any{"resolver": m.Source.Resolver,
		"refs": json.RawMessage(m.Source.Refs)}, "directory": m.Directory})
	sum := sha256.Sum256(full)
	return hex.EncodeToString(sum[:])
}

// ReceiptPath is where the completion receipt of the materialization lives.
func (m FileMaterialization) ReceiptPath() string { return m.Directory + ".complete" }

// AsSource returns the source a write carries: the materialization itself.
func (m FileMaterialization) AsSource() FileSource {
	refs, _ := json.Marshal(m)
	return FileSource{Resolver: MaterializedFilesResolver, Refs: refs}
}

// MaterializedFile is one file of a receipt.
type MaterializedFile struct {
	Path   string `json:"path"`
	Size   int    `json:"size"`
	Digest string `json:"digest"`
}

// FileMaterializationReceipt proves a cached bundle is complete and unchanged.
type FileMaterializationReceipt struct {
	Binding string             `json:"binding"`
	Files   []MaterializedFile `json:"files"`
	Result  json.RawMessage    `json:"result"`
}

// FileMaterializationFromSource decodes the publication metadata of a source, or false for an ordinary source.
func FileMaterializationFromSource(source FileSource) (FileMaterialization, bool) {
	if source.Resolver != MaterializedFilesResolver {
		return FileMaterialization{}, false
	}
	var materialization FileMaterialization
	if err := json.Unmarshal(source.Refs, &materialization); err != nil {
		return FileMaterialization{}, false
	}
	return materialization, true
}

// ParseFileMaterializationReceipt reads a receipt and checks it belongs to binding.
func ParseFileMaterializationReceipt(content []byte, binding string) (FileMaterializationReceipt, error) {
	if len(content) > MaxMaterializationReceiptBytes {
		return FileMaterializationReceipt{}, fmt.Errorf("materialization receipt exceeds its size limit")
	}
	var receipt FileMaterializationReceipt
	if err := json.Unmarshal(content, &receipt); err != nil {
		return FileMaterializationReceipt{}, err
	}
	if len(receipt.Files) == 0 {
		return FileMaterializationReceipt{}, fmt.Errorf("a completion receipt lists at least one file")
	}
	seen := map[string]bool{}
	for _, file := range receipt.Files {
		if seen[file.Path] {
			return FileMaterializationReceipt{}, fmt.Errorf("a completion receipt cannot list a file twice")
		}
		seen[file.Path] = true
	}
	if receipt.Binding != binding {
		return FileMaterializationReceipt{}, fmt.Errorf("materialization receipt belongs to another source binding")
	}
	return receipt, nil
}

// MaterializationStatus says whether a bundle was reused or written, or why it is unavailable.
type MaterializationStatus string

// The materialization statuses.
const (
	MaterializationCached            MaterializationStatus = "cached"
	MaterializationWritten           MaterializationStatus = "written"
	MaterializationInvalid           MaterializationStatus = "invalid"
	MaterializationCheckFailed       MaterializationStatus = "check_failed"
	MaterializationWriteFailed       MaterializationStatus = "write_failed"
	MaterializationMissingCompletion MaterializationStatus = "missing_completion"
	MaterializationReceiptMismatch   MaterializationStatus = "receipt_mismatch"
	MaterializationSandboxLost       MaterializationStatus = "sandbox_lost"
)

// MaterializationOutcome is what a materialize call did.
type MaterializationOutcome struct {
	Result *WriteFilesResult
	Status MaterializationStatus
}

// MaterializationSandbox is the sandbox a materializer writes to and checks: a [Runtime], or a [Manager] that
// provisions it.
type MaterializationSandbox interface {
	Execute(ctx context.Context, request ExecuteRequest) (ExecuteResult, error)
	ReadFile(ctx context.Context, request ReadFileRequest) (ReadFileResult, error)
	WriteFiles(ctx context.Context, request WriteFilesRequest) (WriteFilesResult, error)
	WorkspaceOf(ctx context.Context) (string, error)
}

// FileMaterializer returns a complete cached bundle, or a status that says why it is unavailable. It never fails
// except on cancellation (Python SandboxFileMaterializer).
type FileMaterializer struct {
	sandbox MaterializationSandbox
	// Roots maps a namespace to the folder the sandbox actually writes it to.
	roots map[string]string
	mu    sync.Mutex
	// bindings records the binding of each (root, directory), so a key cannot change its source.
	bindings map[[2]string]string
	// locks serializes the writes of one (root, directory).
	locks map[[2]string]*sync.Mutex
}

// NewFileMaterializer returns a materializer on sandbox.
func NewFileMaterializer(sandbox MaterializationSandbox, roots map[string]string) *FileMaterializer {
	m := &FileMaterializer{sandbox: sandbox, roots: map[string]string{}, bindings: map[[2]string]string{},
		locks: map[[2]string]*sync.Mutex{}}
	for root, actual := range roots {
		normalized, err := NormalizedRoot(root)
		if err != nil {
			continue
		}
		actualNormalized, err := NormalizedRoot(actual)
		if err != nil {
			continue
		}
		m.roots[normalized] = actualNormalized
	}
	return m
}

// EnsureMaterialized writes the bundle of source under root when it is not cached, and returns where it lives.
func (m *FileMaterializer) EnsureMaterialized(ctx context.Context, source FileSource, root, cacheKey string) (*WriteFilesResult, error) {
	outcome := m.Materialize(ctx, source, root, cacheKey)
	if outcome.Result == nil {
		return nil, fmt.Errorf("sandbox file materialization unavailable: %s", outcome.Status)
	}
	return outcome.Result, nil
}

// Materialize does what EnsureMaterialized does, and reports whether the bundle was reused or written, or why not.
func (m *FileMaterializer) Materialize(ctx context.Context, source FileSource, root, cacheKey string) MaterializationOutcome {
	phase := "binding"
	var binding string
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Warn("Sandbox file materialization unavailable", "resolver", source.Resolver, "binding", binding,
				"phase", phase, "reason", "panic")
		}
	}()
	normalizedRoot, err := NormalizedRoot(root)
	if err != nil {
		return MaterializationOutcome{Status: MaterializationInvalid}
	}
	directory, err := NormalizedRelativePath(cacheKey)
	if err != nil {
		return MaterializationOutcome{Status: MaterializationInvalid}
	}
	materialization := FileMaterialization{Source: source, Directory: directory}
	binding = materialization.Binding()
	if err := m.bind(normalizedRoot, materialization); err != nil {
		return MaterializationOutcome{Status: MaterializationInvalid}
	}
	m.mu.Lock()
	key := [2]string{normalizedRoot, materialization.Directory}
	lock, ok := m.locks[key]
	if !ok {
		lock = &sync.Mutex{}
		m.locks[key] = lock
	}
	m.mu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	actual := normalizedRoot
	if relocated, ok := m.roots[normalizedRoot]; ok {
		actual = relocated
	}
	phase = "cache_read"
	cached, status := m.readComplete(ctx, actual, materialization)
	if status == "" {
		return MaterializationOutcome{Result: cached, Status: MaterializationCached}
	}
	phase = "write"
	written, err := m.sandbox.WriteFiles(ctx, WriteFilesRequest{Root: root, Source: materialization.AsSource()})
	if err != nil {
		return m.failure(err, phase, source.Resolver, binding)
	}
	writtenRoot, err := NormalizedRoot(written.Root)
	if err != nil {
		return MaterializationOutcome{Status: MaterializationInvalid}
	}
	if previous, relocated := m.roots[normalizedRoot]; relocated && previous != writtenRoot {
		return MaterializationOutcome{Status: MaterializationInvalid}
	}
	m.roots[normalizedRoot] = writtenRoot
	phase = "publication_check"
	result, status := m.readComplete(ctx, writtenRoot, materialization)
	if status == "" {
		return MaterializationOutcome{Result: result, Status: MaterializationWritten}
	}
	slog.Warn("Sandbox file materialization incomplete", "resolver", source.Resolver, "binding", binding,
		"reason", status)
	return MaterializationOutcome{Status: status}
}

func (m *FileMaterializer) failure(err error, phase, resolver, binding string) MaterializationOutcome {
	if IsLost(err) {
		return MaterializationOutcome{Status: MaterializationSandboxLost}
	}
	status := map[string]MaterializationStatus{
		"binding":           MaterializationInvalid,
		"cache_read":        MaterializationCheckFailed,
		"write":             MaterializationWriteFailed,
		"publication_check": MaterializationCheckFailed,
	}[phase]
	slog.Warn("Sandbox file materialization unavailable", "resolver", resolver, "binding", binding, "phase", phase,
		"reason", "error")
	return MaterializationOutcome{Status: status}
}

// bind records the binding of a (root, directory) and refuses a key that changes its source or overlaps another.
func (m *FileMaterializer) bind(root string, materialization FileMaterialization) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := [2]string{root, materialization.Directory}
	if current, ok := m.bindings[key]; ok {
		if current != materialization.Binding() {
			return fmt.Errorf("an immutable cache key cannot change its file source")
		}
		return nil
	}
	paths := []string{materialization.Directory, materialization.ReceiptPath()}
	for existing, directory := range m.bindings {
		if existing[0] != root {
			continue
		}
		for _, first := range paths {
			for _, second := range []string{existing[1], existing[1] + ".complete"} {
				if PathsOverlap(first, second) {
					return fmt.Errorf("materialized resources and their completion receipts must not overlap")
				}
			}
		}
		_ = directory
	}
	m.bindings[key] = materialization.Binding()
	return nil
}

// readComplete returns the cached result, or the status that says why the bundle is not complete.
func (m *FileMaterializer) readComplete(ctx context.Context, root string,
	materialization FileMaterialization) (*WriteFilesResult, MaterializationStatus) {
	receiptPath := path.Join(root, materialization.ReceiptPath())
	ready, err := m.pathsReady(ctx, map[string]*MaterializedFile{receiptPath: nil}, MaxMaterializationReceiptBytes)
	if err != nil || !ready {
		return nil, MaterializationMissingCompletion
	}
	content, err := m.sandbox.ReadFile(ctx, ReadFileRequest{Path: receiptPath, MaxBytes: MaxMaterializationReceiptBytes})
	if err != nil {
		return nil, MaterializationMissingCompletion
	}
	receipt, err := ParseFileMaterializationReceipt(content.Content, materialization.Binding())
	if err != nil {
		slog.Warn("Sandbox file completion receipt invalid", "binding", materialization.Binding(), "reason", "invalid")
		return nil, MaterializationReceiptMismatch
	}
	directory := path.Join(root, materialization.Directory)
	expected := map[string]*MaterializedFile{}
	for n, file := range receipt.Files {
		expected[path.Join(directory, file.Path)] = &receipt.Files[n]
	}
	ready, err = m.pathsReady(ctx, expected, 0)
	if err != nil || !ready {
		slog.Warn("Sandbox file completion receipt incomplete", "binding", materialization.Binding(),
			"reason", "missing_or_changed_files")
		return nil, MaterializationReceiptMismatch
	}
	return &WriteFilesResult{Root: directory, SourceResult: receipt.Result}, ""
}

// pathsReady checks with one shell command that every path exists, is readable, and has the expected size and
// digest (Python _paths_ready). The checks work in Bashkit as well as remote sandboxes.
func (m *FileMaterializer) pathsReady(ctx context.Context, paths map[string]*MaterializedFile, maxBytes int) (bool, error) {
	parents := map[string]bool{}
	for p := range paths {
		parent := path.Dir(p)
		for parent != "/" {
			parents[parent] = true
			parent = path.Dir(parent)
		}
	}
	var checks []string
	parentList := make([]string, 0, len(parents))
	for parent := range parents {
		parentList = append(parentList, parent)
	}
	sortStringsByDepth(parentList)
	for _, parent := range parentList {
		checks = append(checks, fmt.Sprintf("materialization_parent=%s\n"+
			"if ! test -e \"$materialization_parent\"; then echo missing; exit 0; fi\n"+
			"test -d \"$materialization_parent\" && test -r \"$materialization_parent\" "+
			"&& test -x \"$materialization_parent\" || exit 2", ShellQuote(parent)))
	}
	for p, expected := range paths {
		check := fmt.Sprintf("materialization_path=%s\n"+
			"if ! test -e \"$materialization_path\"; then echo missing; exit 0; fi\n"+
			"test -f \"$materialization_path\" && test -r \"$materialization_path\" || exit 2", ShellQuote(p))
		if expected != nil || maxBytes > 0 {
			check += "\nmaterialization_size=$(wc -c < \"$materialization_path\") || exit 2\n"
			if expected != nil {
				check += fmt.Sprintf("if ! test \"$materialization_size\" -eq %d; then echo missing; exit 0; fi\n",
					expected.Size)
			}
			if maxBytes > 0 {
				check += fmt.Sprintf("if test \"$materialization_size\" -gt %d; then echo oversized; exit 0; fi", maxBytes)
			}
		}
		if expected != nil {
			check += "\nif command -v sha256sum >/dev/null 2>&1; then\n" +
				"    materialization_digest=$(sha256sum < \"$materialization_path\") || exit 2\n" +
				"elif command -v shasum >/dev/null 2>&1; then\n" +
				"    materialization_digest=$(shasum -a 256 < \"$materialization_path\") || exit 2\n" +
				"else\n    exit 2\nfi\n" +
				"materialization_digest=${materialization_digest%% *}\n" +
				fmt.Sprintf("if ! test \"$materialization_digest\" = %s; then echo missing; exit 0; fi",
					ShellQuote(expected.Digest))
		}
		checks = append(checks, check)
	}
	var batch []string
	batchBytes := 0
	flush := func() (bool, error) {
		if len(batch) == 0 {
			return true, nil
		}
		ready, err := m.executeReadyChecks(ctx, batch)
		batch, batchBytes = nil, 0
		return ready, err
	}
	for _, check := range checks {
		checkBytes := len(check) + 1
		if len(batch) > 0 && batchBytes+checkBytes > 32*1024 {
			ready, err := flush()
			if err != nil || !ready {
				return false, err
			}
		}
		batch = append(batch, check)
		batchBytes += checkBytes
	}
	return flush()
}

func (m *FileMaterializer) executeReadyChecks(ctx context.Context, checks []string) (bool, error) {
	command := strings.Join(checks, "\n") + "\necho ready"
	result, err := m.sandbox.Execute(ctx, ExecuteRequest{Command: command, OperationName: "bash", Cwd: orSlash(m.workspace(ctx)),
		TimeoutSeconds: 30})
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(result.Stdout) {
	case "ready":
		return true, nil
	case "missing", "oversized":
		return false, nil
	}
	return false, fmt.Errorf("sandbox could not inspect the materialization cache")
}

// sortStringsByDepth sorts paths by depth, then by name, as Python sorts by (value.count("/"), value).
func (m *FileMaterializer) workspace(ctx context.Context) string {
	workspace, err := m.sandbox.WorkspaceOf(ctx)
	if err != nil {
		return ""
	}
	return workspace
}

func orSlash(workspace string) string {
	if workspace == "" {
		return "/"
	}
	return workspace
}

func sortStringsByDepth(values []string) {
	sort.Slice(values, func(i, j int) bool {
		left, right := strings.Count(values[i], "/"), strings.Count(values[j], "/")
		if left != right {
			return left < right
		}
		return values[i] < values[j]
	})
}

// ResolveMaterializedFiles is the resolver of a materialized source: it resolves the inner source and adds the
// completion receipt (Python _resolve_materialized_files).
func ResolveMaterializedFiles(ctx context.Context, refs json.RawMessage) (ResolvedFiles, error) {
	var materialization FileMaterialization
	if err := json.Unmarshal(refs, &materialization); err != nil {
		return ResolvedFiles{}, err
	}
	resolved, err := ResolveFileSource(ctx, materialization.Source)
	if err != nil {
		slog.Warn("Sandbox file source resolution unavailable", "resolver", materialization.Source.Resolver,
			"reason", "error")
		return ResolvedFiles{}, nil
	}
	if len(resolved.Files) == 0 {
		return ResolvedFiles{}, nil
	}
	receipt := FileMaterializationReceipt{Binding: materialization.Binding(), Result: resolved.Result}
	files := make([]ResolvedFile, 0, len(resolved.Files)+1)
	for _, file := range resolved.Files {
		digest := SHA256Hex(file.Content)
		receipt.Files = append(receipt.Files, MaterializedFile{Path: file.Path, Size: len(file.Content), Digest: digest})
		files = append(files, ResolvedFile{Path: path.Join(materialization.Directory, file.Path), Content: file.Content,
			Executable: file.Executable, ReadOnly: file.ReadOnly})
	}
	receiptContent, err := json.Marshal(receipt)
	if err != nil {
		return ResolvedFiles{}, err
	}
	if len(receiptContent) > MaxMaterializationReceiptBytes {
		return ResolvedFiles{}, fmt.Errorf("materialization receipt exceeds its size limit")
	}
	files = append(files, ResolvedFile{Path: materialization.ReceiptPath(), Content: receiptContent})
	return ResolvedFiles{Files: files, Result: resolved.Result}, nil
}

func init() {
	_ = RegisterFileResolver(MaterializedFilesResolver, ResolveMaterializedFiles)
}
