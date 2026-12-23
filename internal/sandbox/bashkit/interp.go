package bashkit

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

// Limits bound one command of the virtual bash (Python bashkit.Bash's max_commands, max_loop_iterations, max_memory
// and timeout_seconds).
type Limits struct {
	MaxCommands       int
	MaxLoopIterations int
	// Timeout bounds the whole command; 0 for 300 seconds.
	Timeout time.Duration
}

// DefaultTimeout is the timeout of a command that sets none.
const DefaultTimeout = 300 * time.Second

// Result is the outcome of one command.
type Result struct {
	Stdout          string
	Stderr          string
	ExitCode        int
	StdoutTruncated bool
	StderrTruncated bool
	// TimedOut says the command was stopped at its timeout.
	TimedOut bool
}

// maxOutput is the most one stream keeps.
const maxOutput = 1024 * 1024

// Interpreter runs shell commands on the in-memory filesystem.
type Interpreter struct {
	fs      *fileSystem
	limits  Limits
	mu      sync.Mutex
	env     map[string]string
	cwd     string
	network NetworkPolicy
}

// NetworkPolicy decides whether a command may reach a URL (Python BashkitNetworkDefinition).
type NetworkPolicy struct {
	AllowAll        bool
	Allow           []string
	BlockPrivateIPs bool
}

// Allows reports whether url is reachable.
func (n *NetworkPolicy) Allows(url string) bool {
	if n == nil {
		return false
	}
	if n.AllowAll {
		return true
	}
	for _, prefix := range n.Allow {
		if strings.HasPrefix(url, prefix) {
			return true
		}
	}
	return false
}

// NewInterpreter returns an interpreter on fs.
func NewInterpreter(fs *fileSystem, env map[string]string, cwd string, limits Limits) *Interpreter {
	if cwd == "" {
		cwd = "/workspace"
	}
	if limits.Timeout <= 0 {
		limits.Timeout = DefaultTimeout
	}
	if limits.MaxCommands <= 0 {
		limits.MaxCommands = 1000
	}
	if limits.MaxLoopIterations <= 0 {
		limits.MaxLoopIterations = 10000
	}
	return &Interpreter{fs: fs, limits: limits, env: env, cwd: cwd}
}

// SetNetwork sets the policy of outbound requests.
func (i *Interpreter) SetNetwork(policy *NetworkPolicy) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if policy == nil {
		i.network = NetworkPolicy{}
		return
	}
	i.network = *policy
}

// Execute runs a command.
func (i *Interpreter) Execute(ctx context.Context, command string) Result {
	runCtx, cancel := context.WithTimeout(ctx, i.limits.Timeout)
	defer cancel()
	var stdout, stderr limitedBuffer
	runner, err := interp.New(
		interp.Params(""),
		interp.Env(expand.ListEnviron(i.expandedEnv()...)),
		interp.StdIO(nil, &stdout, &stderr),
		interp.OpenHandler(i.openHandler),
		interp.ReadDirHandler2(i.readDirHandler),
		interp.StatHandler(i.statHandler),
		interp.AccessHandler(i.accessHandler),
		interp.CallHandler(routeBuiltin),
		interp.ExecHandler(i.execHandler),
	)
	if err != nil {
		return Result{Stderr: err.Error(), ExitCode: 1}
	}
	// The runner's directory is a path of the virtual filesystem, which the host cannot stat.
	runner.Dir = i.cwd
	runner.Reset()
	parsed, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return Result{Stderr: "syntax error: " + err.Error(), ExitCode: 2}
	}
	err = runner.Run(runCtx, parsed)
	if runCtx.Err() != nil {
		return Result{Stdout: stdout.String(), Stderr: strings.TrimSuffix(stderr.String(), "\n") +
			"\nBashkit sandbox command timed out", ExitCode: 124, TimedOut: true,
			StdoutTruncated: stdout.wasTruncated(), StderrTruncated: stderr.wasTruncated()}
	}
	if err != nil {
		if status, ok := interp.IsExitStatus(err); ok {
			return Result{ExitCode: int(status), Stdout: stdout.String(), Stderr: stderr.String(),
				StdoutTruncated: stdout.wasTruncated(), StderrTruncated: stderr.wasTruncated()}
		}
		return Result{ExitCode: 1, Stdout: stdout.String(), Stderr: stderr.String() + err.Error(),
			StdoutTruncated: stdout.wasTruncated(), StderrTruncated: stderr.wasTruncated()}
	}
	return Result{Stdout: stdout.String(), Stderr: stderr.String(), StdoutTruncated: stdout.wasTruncated(),
		StderrTruncated: stderr.wasTruncated()}
}

func (i *Interpreter) expandedEnv() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	env := make([]string, 0, len(i.env)+1)
	for key, value := range i.env {
		env = append(env, key+"="+value)
	}
	return env
}

type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len()+len(p) > maxOutput {
		b.truncated = true
		p = p[:max(0, maxOutput-b.buf.Len())]
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *limitedBuffer) wasTruncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

// builtinPrefix routes a command the virtual bash implements itself to the exec handler, past the interpreter's
// own builtins of the same name.
const builtinPrefix = "__bashkit_"

// routeBuiltin renames the commands the virtual bash implements, so the interpreter runs them through the exec
// handler instead of its own builtin of that name.
func routeBuiltin(_ context.Context, args []string) ([]string, error) {
	if len(args) > 0 && isBuiltinCommand(args[0]) {
		args[0] = builtinPrefix + args[0]
	}
	return args, nil
}

// abs resolves name against the interpreter's directory.
func (i *Interpreter) abs(name string) string {
	if strings.HasPrefix(name, "/") {
		return path.Clean(name)
	}
	return path.Join(i.cwd, name)
}

// openHandler serves the shell's file reads and writes from the in-memory filesystem.
func (i *Interpreter) openHandler(_ context.Context, name string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
	full := i.abs(name)
	writing := flag&(os.O_WRONLY|os.O_RDWR) != 0
	if writing {
		if flag&os.O_CREATE != 0 {
			if err := i.fs.MkdirAll(path.Dir(full)); err != nil {
				return nil, err
			}
		} else if !i.fs.Exists(full) {
			return nil, ErrNotExist
		}
		if flag&os.O_TRUNC != 0 {
			if err := i.fs.WriteFile(full, nil, perm); err != nil {
				return nil, err
			}
		}
		return &memWriter{fs: i.fs, name: full, appendMode: flag&os.O_APPEND != 0}, nil
	}
	content, err := i.fs.ReadFile(full)
	if err != nil {
		return nil, err
	}
	return &memReader{Reader: bytes.NewReader(content)}, nil
}

// memWriter writes to the in-memory filesystem on Close.
type memWriter struct {
	fs         *fileSystem
	name       string
	appendMode bool
	buf        bytes.Buffer
}

func (w *memWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }

func (w *memWriter) Read(p []byte) (int, error) { return 0, io.EOF }

func (w *memWriter) Close() error {
	content := w.buf.Bytes()
	if w.appendMode {
		existing, err := w.fs.ReadFile(w.name)
		if err == nil {
			content = append(existing, content...)
		}
	}
	return w.fs.WriteFile(w.name, content, 0o644)
}

// memReader is a closed file reader.
type memReader struct {
	*bytes.Reader
}

func (r *memReader) Close() error { return nil }

func (r *memReader) Write(p []byte) (int, error) { return 0, io.ErrClosedPipe }

// readDirHandler lists a folder of the in-memory filesystem.
func (i *Interpreter) readDirHandler(_ context.Context, name string) ([]fs.DirEntry, error) {
	full := i.abs(name)
	names, err := i.fs.List(full)
	if err != nil {
		return nil, err
	}
	entries := make([]fs.DirEntry, 0, len(names))
	for _, entryName := range names {
		entry, err := i.fs.Stat(path.Join(full, entryName))
		if err != nil {
			continue
		}
		entries = append(entries, &memDirEntry{info: &memFileInfo{entry: entry, name: entryName}})
	}
	return entries, nil
}

// statHandler stats a path of the in-memory filesystem.
func (i *Interpreter) statHandler(_ context.Context, name string, _ bool) (fs.FileInfo, error) {
	entry, err := i.fs.Stat(i.abs(name))
	if err != nil {
		return nil, err
	}
	return &memFileInfo{entry: entry, name: path.Base(name)}, nil
}

// accessHandler checks a path of the in-memory filesystem: every existing path is readable, writable and
// executable, as the sandbox runs as one user.
func (i *Interpreter) accessHandler(_ context.Context, name string, mode interp.AccessMode) error {
	_, err := i.fs.Stat(i.abs(name))
	return err
}

type memDirEntry struct{ info fs.FileInfo }

func (e *memDirEntry) Name() string               { return e.info.Name() }
func (e *memDirEntry) IsDir() bool                { return e.info.IsDir() }
func (e *memDirEntry) Type() fs.FileMode          { return e.info.Mode().Type() }
func (e *memDirEntry) Info() (fs.FileInfo, error) { return e.info, nil }

type memFileInfo struct {
	entry *entry
	name  string
}

func (f *memFileInfo) Name() string { return f.name }
func (f *memFileInfo) Size() int64  { return int64(len(f.entry.content)) }
func (f *memFileInfo) Mode() fs.FileMode {
	mode := f.entry.mode
	if f.entry.isDir {
		mode |= fs.ModeDir | 0o111
	}
	return mode
}
func (f *memFileInfo) ModTime() time.Time { return f.entry.modTime }
func (f *memFileInfo) IsDir() bool        { return f.entry.isDir }
func (f *memFileInfo) Sys() any           { return nil }
