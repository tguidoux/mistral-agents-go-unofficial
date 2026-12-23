package bashkit

import (
	"errors"

	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrNotExist is the error of a missing file.
var ErrNotExist = errors.New("no such file or directory")

// ErrIsDirectory is the error of a read of a folder.
var ErrIsDirectory = errors.New("is a directory")

// ErrNotDirectory is the error of a write under a file.
var ErrNotDirectory = errors.New("not a directory")

// fileSystem is the in-memory filesystem the virtual bash runs on: a tree of folders and files, with the host
// folders the sandbox mounts (the workspace, writable, and the file roots, read-only).
type fileSystem struct {
	mu      sync.Mutex
	entries map[string]*entry
	// mounts maps a sandbox path to the host folder it shows.
	mounts map[string]*mount
}

type entry struct {
	isDir    bool
	content  []byte
	mode     os.FileMode
	modTime  time.Time
	children map[string]*entry
}

type mount struct {
	host     string
	writable bool
}

// NewFileSystem returns an empty in-memory filesystem.
func NewFileSystem() *fileSystem {
	root := &entry{isDir: true, mode: 0o755, children: map[string]*entry{}}
	fs := &fileSystem{entries: map[string]*entry{"/": root}, mounts: map[string]*mount{}}
	for _, folder := range []string{"/workspace", "/tmp", "/root", "/usr", "/etc", "/var", "/opt"} {
		_ = fs.mkdirAll(folder)
	}
	return fs
}

// Mount shows the host folder at the sandbox path.
func (fs *fileSystem) Mount(sandboxPath, host string, writable bool) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.mounts[path.Clean(sandboxPath)] = &mount{host: host, writable: writable}
}

func splitPath(p string) []string {
	p = path.Clean(p)
	if p == "/" {
		return nil
	}
	return strings.Split(strings.TrimPrefix(p, "/"), "/")
}

// longestMount returns the mount p falls under, and the path under it.
func (fs *fileSystem) longestMount(p string) (*mount, string, string) {
	best := ""
	for root := range fs.mounts {
		if (p == root || strings.HasPrefix(p, root+"/")) && len(root) > len(best) {
			best = root
		}
	}
	if best == "" {
		return nil, "", ""
	}
	return fs.mounts[best], best, strings.TrimPrefix(strings.TrimPrefix(p, best), "/")
}

// resolve returns the entry of p, or ErrNotExist.
func (fs *fileSystem) resolve(p string) (*entry, error) {
	p = path.Clean(p)
	if mount, _, rest := fs.longestMount(p); mount != nil {
		return fs.resolveMounted(mount, rest)
	}
	current := fs.entries["/"]
	if p == "/" {
		return current, nil
	}
	for _, part := range splitPath(p) {
		if !current.isDir {
			return nil, ErrNotDirectory
		}
		next, ok := current.children[part]
		if !ok {
			return nil, ErrNotExist
		}
		current = next
	}
	return current, nil
}

func (fs *fileSystem) resolveMounted(mount *mount, rest string) (*entry, error) {
	host := mount.host
	if rest != "" {
		host = joinHost(host, rest)
	}
	info, err := os.Stat(host)
	if err != nil {
		return nil, ErrNotExist
	}
	e := &entry{isDir: info.IsDir(), mode: info.Mode(), modTime: info.ModTime()}
	if !e.isDir {
		content, err := os.ReadFile(host)
		if err != nil {
			return nil, ErrNotExist
		}
		e.content = content
	}
	return e, nil
}

func joinHost(host, rest string) string {
	return host + string(os.PathSeparator) + strings.ReplaceAll(rest, "/", string(os.PathSeparator))
}

// ReadFile returns the content of p.
func (fs *fileSystem) ReadFile(p string) ([]byte, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	e, err := fs.resolve(p)
	if err != nil {
		return nil, err
	}
	if e.isDir {
		return nil, ErrIsDirectory
	}
	return append([]byte(nil), e.content...), nil
}

// Stat returns the entry of p.
func (fs *fileSystem) Stat(p string) (*entry, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.resolve(p)
}

// Exists reports whether p exists.
func (fs *fileSystem) Exists(p string) bool {
	_, err := fs.Stat(p)
	return err == nil
}

// MkdirAll creates p and its parents.
func (fs *fileSystem) MkdirAll(p string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.mkdirAll(p)
}

func (fs *fileSystem) mkdirAll(p string) error {
	p = path.Clean(p)
	if mount, _, rest := fs.longestMount(p); mount != nil {
		if !mount.writable {
			return errors.New("read-only file system")
		}
		return os.MkdirAll(joinHost(mount.host, rest), 0o755)
	}
	current := fs.entries["/"]
	parts := splitPath(p)
	for i, part := range parts {
		next, ok := current.children[part]
		if !ok {
			next = &entry{isDir: true, mode: 0o755, modTime: time.Now(), children: map[string]*entry{}}
			current.children[part] = next
		}
		if !next.isDir {
			return &os.PathError{Op: "mkdir", Path: strings.Join(parts[:i+1], "/"), Err: ErrNotDirectory}
		}
		current = next
	}
	return nil
}

// WriteFile writes content to p, creating its parents.
func (fs *fileSystem) WriteFile(p string, content []byte, mode os.FileMode) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.writeFile(p, content, mode)
}

func (fs *fileSystem) writeFile(p string, content []byte, mode os.FileMode) error {
	p = path.Clean(p)
	if mount, _, rest := fs.longestMount(p); mount != nil {
		if !mount.writable {
			return errors.New("read-only file system")
		}
		host := joinHost(mount.host, rest)
		if err := os.MkdirAll(path.Dir(host), 0o755); err != nil {
			return err
		}
		return os.WriteFile(host, content, mode)
	}
	parent := path.Dir(p)
	if err := fs.mkdirAll(parent); err != nil {
		return err
	}
	folder, err := fs.resolve(parent)
	if err != nil {
		return err
	}
	name := path.Base(p)
	if existing, ok := folder.children[name]; ok && existing.isDir {
		return &os.PathError{Op: "write", Path: p, Err: ErrIsDirectory}
	}
	folder.children[name] = &entry{content: append([]byte(nil), content...), mode: mode, modTime: time.Now()}
	return nil
}

// Remove deletes p, a file or an empty folder.
func (fs *fileSystem) Remove(p string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.remove(p)
}

func (fs *fileSystem) remove(p string) error {
	p = path.Clean(p)
	if mount, _, rest := fs.longestMount(p); mount != nil {
		if !mount.writable {
			return errors.New("read-only file system")
		}
		return os.Remove(joinHost(mount.host, rest))
	}
	if p == "/" {
		return errors.New("cannot remove /")
	}
	parent, err := fs.resolve(path.Dir(p))
	if err != nil {
		return err
	}
	name := path.Base(p)
	child, ok := parent.children[name]
	if !ok {
		return ErrNotExist
	}
	if child.isDir && len(child.children) > 0 {
		return errors.New("directory not empty")
	}
	delete(parent.children, name)
	return nil
}

// RemoveAll deletes p and everything under it.
func (fs *fileSystem) RemoveAll(p string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	p = path.Clean(p)
	if mount, _, rest := fs.longestMount(p); mount != nil {
		if !mount.writable {
			return errors.New("read-only file system")
		}
		return os.RemoveAll(joinHost(mount.host, rest))
	}
	if p == "/" {
		fs.entries["/"] = &entry{isDir: true, mode: 0o755, children: map[string]*entry{}}
		return nil
	}
	parent, err := fs.resolve(path.Dir(p))
	if err != nil {
		return err
	}
	delete(parent.children, path.Base(p))
	return nil
}

// List returns the names under p, sorted.
func (fs *fileSystem) List(p string) ([]string, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	e, err := fs.resolve(p)
	if err != nil {
		return nil, err
	}
	if !e.isDir {
		return nil, ErrNotDirectory
	}
	if mount, _, rest := fs.longestMount(path.Clean(p)); mount != nil {
		host := mount.host
		if rest != "" {
			host = joinHost(host, rest)
		}
		entries, err := os.ReadDir(host)
		if err != nil {
			return nil, ErrNotExist
		}
		names := make([]string, 0, len(entries))
		for _, item := range entries {
			names = append(names, item.Name())
		}
		sort.Strings(names)
		return names, nil
	}
	names := make([]string, 0, len(e.children))
	for name := range e.children {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// Chmod changes the mode of p.
func (fs *fileSystem) Chmod(p string, mode os.FileMode) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	e, err := fs.resolve(p)
	if err != nil {
		return err
	}
	e.mode = mode
	return nil
}
