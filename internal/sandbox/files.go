package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	cryptoRand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// The sandbox file roots (Python HARNESS_FILES_ROOT, SANDBOX_FILES_ROOT and the previous root).
const (
	// HarnessFilesRoot holds the files the harness itself saves, such as an oversized tool result.
	HarnessFilesRoot = "/harness-files"
	// FilesRoot holds the files the SDK writes: skills, uploads, hook files.
	FilesRoot         = "/tmp/agent-files"
	previousFilesRoot = "/tmp/vibe-harness-files"
	// HookFilesRoot holds the files a sandbox hook writes with HookSandbox.WriteFile.
	HookFilesRoot = FilesRoot + "/hooks"
	// MaxInlineFileBytes is the largest file a write request may carry inline.
	MaxInlineFileBytes = 1024 * 1024
)

// FileSource names a resolver and what it resolves (Python FileSource): only references enter a request, the bytes
// are resolved by the process that writes them.
type FileSource struct {
	Resolver string
	Refs     json.RawMessage
}

// ResolvedFile is one file to write.
type ResolvedFile struct {
	Path       string
	Content    []byte
	Executable bool
	ReadOnly   bool
}

// ResolvedFiles is what a resolver returned.
type ResolvedFiles struct {
	Files []ResolvedFile
	// Result is what the resolver reports about the files, such as a skill catalog.
	Result json.RawMessage
}

// FileResolver turns references into files.
type FileResolver func(ctx context.Context, refs json.RawMessage) (ResolvedFiles, error)

var (
	resolversMu sync.RWMutex
	// resolvers are registered by name; the inline resolver is built in.
	resolvers = map[string]FileResolver{}
)

// InlineResolver is the built-in resolver of files carried in the request.
const InlineResolver = "inline"

// ErrUnknownResolver is returned for a source whose resolver is not registered.
var ErrUnknownResolver = errors.New("no file resolver is registered")

// unknownResolverError names the resolver no one registered, with Python resolve_file_source's message.
type unknownResolverError struct{ name string }

func (e *unknownResolverError) Error() string {
	return "no file resolver named " + pyfmt.Repr(e.name) + " is registered on this worker"
}

func (e *unknownResolverError) Is(target error) bool { return target == ErrUnknownResolver }

// RegisterFileResolver registers the resolver of name. Registering another resolver under a name already taken
// fails.
func RegisterFileResolver(name string, resolver FileResolver) error {
	if name == InlineResolver {
		return fmt.Errorf("%s names a built-in file resolver", pyfmt.Repr(name))
	}
	resolversMu.Lock()
	defer resolversMu.Unlock()
	if current, ok := resolvers[name]; ok && fmt.Sprintf("%p", current) != fmt.Sprintf("%p", resolver) {
		return fmt.Errorf("another file resolver is already registered as %s", pyfmt.Repr(name))
	}
	resolvers[name] = resolver
	return nil
}

type inlineFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// InlineFileSource is a source of one text file carried in the request (Python inline_file_source).
func InlineFileSource(path, content string) (FileSource, error) {
	files := []inlineFile{{Path: path, Content: content}}
	refs, err := json.Marshal(files)
	if err != nil {
		return FileSource{}, err
	}
	if len(refs) > MaxInlineFileBytes {
		return FileSource{}, fmt.Errorf("%d encoded bytes exceed the %d-byte limit for a file carried in the write "+
			"request", len(refs), MaxInlineFileBytes)
	}
	return FileSource{Resolver: InlineResolver, Refs: refs}, nil
}

// ResolveFileSource resolves a source into files with normalized, distinct paths (Python resolve_file_source).
func ResolveFileSource(ctx context.Context, source FileSource) (ResolvedFiles, error) {
	var resolve FileResolver
	if source.Resolver == InlineResolver {
		resolve = resolveInlineFiles
	} else {
		resolversMu.RLock()
		resolve = resolvers[source.Resolver]
		resolversMu.RUnlock()
		if resolve == nil {
			return ResolvedFiles{}, &unknownResolverError{name: source.Resolver}
		}
	}
	resolved, err := resolve(ctx, source.Refs)
	if err != nil {
		return ResolvedFiles{}, err
	}
	seen := map[string]bool{}
	files := make([]ResolvedFile, 0, len(resolved.Files))
	for _, file := range resolved.Files {
		path, err := NormalizedRelativePath(file.Path)
		if err != nil {
			return ResolvedFiles{}, err
		}
		if seen[path] {
			return ResolvedFiles{}, fmt.Errorf("file source %s returned %s twice", pyfmt.Repr(source.Resolver),
				pyfmt.Repr(path))
		}
		seen[path] = true
		file.Path = path
		files = append(files, file)
	}
	return ResolvedFiles{Files: files, Result: resolved.Result}, nil
}

func resolveInlineFiles(_ context.Context, refs json.RawMessage) (ResolvedFiles, error) {
	var files []inlineFile
	if err := json.Unmarshal(refs, &files); err != nil {
		return ResolvedFiles{}, fmt.Errorf("inline file source: %w", err)
	}
	out := make([]ResolvedFile, 0, len(files))
	for _, file := range files {
		out = append(out, ResolvedFile{Path: file.Path, Content: []byte(file.Content)})
	}
	return ResolvedFiles{Files: out}, nil
}

// NormalizedRelativePath checks that path is relative to a root and stays under it (Python normalized_relative_path).
func NormalizedRelativePath(path string) (string, error) {
	if path == "" || strings.ContainsRune(path, 0) || strings.Contains(path, "\\") || strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("file path must be relative to the root: %s", pyfmt.Repr(path))
	}
	for _, part := range strings.Split(path, "/") {
		if part == ".." {
			return "", fmt.Errorf("file path must stay under the root: %s", pyfmt.Repr(path))
		}
	}
	normalized := pathpkg.Clean(path)
	if normalized == "." {
		return "", fmt.Errorf("file path must name a file: %s", pyfmt.Repr(path))
	}
	return normalized, nil
}

// NormalizedRoot checks that root is an absolute path without ".." (Python normalized_sandbox_root).
func NormalizedRoot(root string) (string, error) {
	if strings.ContainsRune(root, 0) || !strings.HasPrefix(root, "/") {
		return "", fmt.Errorf("sandbox root must be an absolute path without '..': %s", pyfmt.Repr(root))
	}
	for _, part := range strings.Split(root, "/") {
		if part == ".." {
			return "", fmt.Errorf("sandbox root must be an absolute path without '..': %s", pyfmt.Repr(root))
		}
	}
	normalized := "/" + strings.TrimPrefix(pathpkg.Clean(root), "/")
	if normalized == "/" {
		return "", fmt.Errorf("sandbox root must not be '/'")
	}
	return normalized, nil
}

// PathsOverlap reports whether one path is the other or lies under it (Python sandbox_paths_overlap).
func PathsOverlap(first, second string) bool {
	return first == second || strings.HasPrefix(first, second+"/") || strings.HasPrefix(second, first+"/")
}

// PreviousFilesFolder returns the folder of the previous files root a path names, or "" (Python
// previous_sandbox_files_folder).
func PreviousFilesFolder(path string) string {
	if !strings.HasPrefix(path, previousFilesRoot+"/") {
		return ""
	}
	name := strings.TrimPrefix(path, previousFilesRoot+"/")
	if dot := strings.IndexByte(name, '/'); dot >= 0 {
		name = name[:dot]
	}
	if name == "" || name == "." || name == ".." {
		return ""
	}
	return previousFilesRoot + "/" + name
}

// WriteFilesToFolder writes files under a host folder (Python write_files_to_folder). The writes go through an
// os.Root: neither ".." nor a symlink already in the folder leads a file out of it.
func WriteFilesToFolder(folder string, files []ResolvedFile) error {
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, file := range files {
		target := filepath.FromSlash(file.Path)
		if err := root.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		mode := fileMode(file)
		if info, err := root.Lstat(target); err == nil && (info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
			// A symlink is replaced by the file, never written through.
			_ = root.Remove(target)
		}
		if err := root.WriteFile(target, file.Content, mode); err != nil {
			return err
		}
		_ = root.Chmod(target, mode)
	}
	return nil
}

func fileMode(file ResolvedFile) os.FileMode {
	switch {
	case file.ReadOnly:
		return 0o444
	case file.Executable:
		return 0o755
	}
	return 0o644
}

// RemoveTree removes a folder and its content, making read-only entries writable first (Python remove_tree).
func RemoveTree(path string) error {
	makeWritable := func(name string) {
		_ = os.Chmod(name, 0o700)
	}
	var walk func(string) error
	walk = func(current string) error {
		entries, err := os.ReadDir(current)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		for _, entry := range entries {
			full := filepath.Join(current, entry.Name())
			if entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
				if err := walk(full); err != nil {
					return err
				}
				continue
			}
			makeWritable(full)
			if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		makeWritable(current)
		return os.Remove(current)
	}
	if err := walk(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// FilesToTar builds the uncompressed tar archive of files (Python files_to_tar).
func FilesToTar(files []ResolvedFile) ([]byte, error) {
	var buffer bytes.Buffer
	writtenAt := time.Now()
	writer := tar.NewWriter(&buffer)
	for _, file := range files {
		header := &tar.Header{Name: file.Path, Size: int64(len(file.Content)), Mode: int64(fileMode(file)),
			ModTime: writtenAt, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if err := writer.WriteHeader(header); err != nil {
			return nil, err
		}
		if _, err := writer.Write(file.Content); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// UploadPartBytes is the size of one part of an uploaded bundle (Python UPLOAD_PART_BYTES).
const UploadPartBytes = 3 * 1024 * 1024

// UploadPrefix is a fresh prefix for the parts of one upload attempt.
func UploadPrefix() string {
	var b [16]byte
	_, _ = cryptoRand.Read(b[:])
	return "/tmp/agents-sdk-files-" + hex.EncodeToString(b[:])
}

// UploadParts splits data into base64 parts of at most UploadPartBytes, each written by write.
func UploadParts(ctx context.Context, data []byte, prefix string, write func(part string, encoded []byte) error) (parts []string, err error) {
	for start := 0; start < len(data); start += UploadPartBytes {
		part := fmt.Sprintf("%s.%05d", prefix, len(parts))
		parts = append(parts, part)
		end := min(start+UploadPartBytes, len(data))
		encoded := make([]byte, base64.StdEncoding.EncodedLen(end-start))
		base64.StdEncoding.Encode(encoded, data[start:end])
		if err := write(part, encoded); err != nil {
			return parts, err
		}
	}
	return parts, nil
}

// ExtractFilesCommand is the command that extracts uploaded parts under root (Python extract_files_command).
func ExtractFilesCommand(prefix string, count int, root string, replace bool, bundleDirectory string) string {
	args := []string{"python3", "-I", "-c", ExtractFilesProgram, prefix, fmt.Sprint(count), root,
		map[bool]string{true: "1", false: "0"}[replace], bundleDirectory}
	var b strings.Builder
	for i, arg := range args {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(ShellQuote(arg))
	}
	return b.String()
}

// ExtractFilesProgram decodes the base64 parts at prefix and extracts the gzipped tar they form (Python
// EXTRACT_FILES_PROGRAM).
const ExtractFilesProgram = `
import base64, fcntl, io, os, shutil, sys, tarfile
prefix, count, target, replace = sys.argv[1], int(sys.argv[2]), sys.argv[3], sys.argv[4] == "1"
bundle_directory = sys.argv[5]
parts = [f"{prefix}.{index:05d}" for index in range(count)]
data = io.BytesIO()
for part in parts:
    with open(part, encoding="ascii") as handle:
        data.write(base64.b64decode(handle.read()))
    os.remove(part)
data.seek(0)
destination = os.path.join(target, bundle_directory) if bundle_directory else target
parent = os.path.dirname(destination)
os.makedirs(parent, exist_ok=True)
stage = None
if replace or bundle_directory:
    stage = os.path.join(parent, ".agents-sdk-files-" + os.urandom(8).hex())
    os.mkdir(stage)
extraction_root = stage if stage else target
os.makedirs(extraction_root, exist_ok=True)
try:
    with tarfile.open(fileobj=data, mode="r:gz") as archive:
        files = [member for member in archive.getmembers() if member.isfile()]
        read_only = [member for member in files if not member.mode & 0o222]
        if not stage:
            real_root = os.path.realpath(extraction_root)
            for member in files:
                path = os.path.join(extraction_root, member.name)
                if (
                    os.path.realpath(path).startswith(real_root + os.sep)
                    and os.path.isfile(path)
                    and not os.access(path, os.W_OK)
                ):
                    os.remove(path)
        try:
            archive.extractall(extraction_root, filter="data")
        except TypeError:
            archive.extractall(extraction_root)
    for member in read_only:
        os.chmod(os.path.join(extraction_root, member.name), member.mode & 0o555)
    if stage:
        prepared = os.path.join(stage, bundle_directory) if bundle_directory else stage
        lock_path = os.path.join(parent, "." + os.path.basename(destination) + ".agents-sdk-files.lock")
        with open(lock_path, "a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            if os.path.isdir(destination) and not os.path.islink(destination):
                shutil.rmtree(destination)
            elif os.path.lexists(destination):
                os.remove(destination)
            os.rename(prepared, destination)
            if bundle_directory:
                os.replace(prepared + ".complete", destination + ".complete")
finally:
    if stage and os.path.isdir(stage):
        shutil.rmtree(stage)
`

// ShellQuote quotes s for a POSIX shell (Python shlex.quote).
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%+=:,./-_@", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// ShellJoin quotes and joins arguments (Python shlex.join).
func ShellJoin(args ...string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = ShellQuote(arg)
	}
	return strings.Join(quoted, " ")
}

// SHA256Hex is the hex SHA-256 of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// CanonicalJSON encodes value as Python json.dumps(sort_keys=True, separators=(",", ":")).
func CanonicalJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	if err := canonicalEncode(&buffer, value); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func canonicalEncode(out *bytes.Buffer, value any) error {
	switch v := value.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(v))
	case string:
		encoded, _ := json.Marshal(v)
		out.Write(encoded)
	case json.Number:
		out.WriteString(v.String())
	case int:
		out.WriteString(strconv.Itoa(v))
	case int64:
		out.WriteString(strconv.FormatInt(v, 10))
	case float64:
		encoded, _ := json.Marshal(v)
		out.Write(encoded)
	case json.RawMessage:
		decoded := json.NewDecoder(bytes.NewReader(v))
		decoded.UseNumber()
		var anyValue any
		if err := decoded.Decode(&anyValue); err != nil {
			return err
		}
		return canonicalEncode(out, anyValue)
	case []any:
		out.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := canonicalEncode(out, item); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			encoded, _ := json.Marshal(key)
			out.Write(encoded)
			out.WriteByte(':')
			if err := canonicalEncode(out, v[key]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return err
		}
		decoded := json.NewDecoder(bytes.NewReader(encoded))
		decoded.UseNumber()
		var anyValue any
		if err := decoded.Decode(&anyValue); err != nil {
			return err
		}
		return canonicalEncode(out, anyValue)
	}
	return nil
}

// ProxyTokenMask is what a Sandbox Proxy token in a command's output becomes.
const ProxyTokenMask = "********"

// proxyTokenHead starts every Sandbox Proxy token: the base64url of the JSON whose sorted keys start with "exp".
const proxyTokenHead = "eyJleHAiO"

// MaskProxyTokens masks each Sandbox Proxy token in output (Python mask_proxy_tokens, whose pattern is
// eyJleHAiO(?:(?!eyJleHAiO)[\w-])+\.[\w-]{43}: a payload of word characters that holds no second head, a dot,
// then the 43 characters of an HMAC-SHA256 signature).
func MaskProxyTokens(output string) string {
	if !strings.Contains(output, proxyTokenHead) {
		return output
	}
	var b strings.Builder
	for {
		start := strings.Index(output, proxyTokenHead)
		if start < 0 {
			b.WriteString(output)
			return b.String()
		}
		b.WriteString(output[:start])
		rest := output[start:]
		if end := proxyTokenEnd(rest); end > 0 {
			b.WriteString(ProxyTokenMask)
			output = rest[end:]
			continue
		}
		b.WriteString(proxyTokenHead)
		output = rest[len(proxyTokenHead):]
	}
}

// proxyTokenEnd returns the length of the token that starts s, or 0.
func proxyTokenEnd(s string) int {
	n := len(proxyTokenHead)
	for n < len(s) && isWordByte(s[n]) {
		if strings.HasPrefix(s[n:], proxyTokenHead) {
			return 0
		}
		n++
	}
	if n == len(proxyTokenHead) || n >= len(s) || s[n] != '.' {
		return 0
	}
	n++
	start := n
	for n < len(s) && isWordByte(s[n]) {
		n++
	}
	if n-start != 43 {
		return 0
	}
	return n
}

func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}
