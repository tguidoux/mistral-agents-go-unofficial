// Package gotool gives the tests that build a Go project a go command and this repository's module root, under
// `go test` and under Bazel alike.
//
// Under `go test` the go command is `go` on the PATH and the module root is found from the test's directory.
// Under Bazel the test names two runfiles in its environment: GO_TOOL_RLOCATIONPATH, the hermetic Go SDK's go
// command ($(rlocationpath @rules_go//go)), and MODULE_ANCHOR_RLOCATIONPATH, a source file of the test's package
// whose runfile links back to the checkout, the module a test project replaces the SDK with. Setup then puts that
// go command first on the PATH, so the commands the tests run (the agents CLI, the loader) use it too, and keeps
// the module and build caches under the test's TEST_TMPDIR. Downloading a project's modules needs the network: the
// Bazel targets are tagged "requires-network".
package gotool

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The environment variables a Bazel test sets to the rlocation paths of its runfiles.
const (
	GoToolEnv       = "GO_TOOL_RLOCATIONPATH"
	ModuleAnchorEnv = "MODULE_ANCHOR_RLOCATIONPATH"
)

var (
	setupOnce sync.Once
	setupErr  error
	goCommand = "go"
	goFlags   = "-mod=mod"
)

// Setup prepares the process to build Go projects and returns the go command to run. Under Bazel it configures
// the environment once for the whole test binary; under `go test` it changes nothing.
func Setup(t *testing.T) string {
	t.Helper()
	setupOnce.Do(func() { setupErr = setup() })
	if setupErr != nil {
		t.Fatalf("set up the go command: %v", setupErr)
	}
	return goCommand
}

// Flags are the GOFLAGS of a test build: modules resolve as needed and, under Bazel, the module cache stays
// writable so that the test's temporary directory can be removed.
func Flags(t *testing.T) string {
	t.Helper()
	Setup(t)
	return goFlags
}

// UnderBazel reports whether the test runs with the hermetic go command of its Bazel target.
func UnderBazel() bool { return os.Getenv(GoToolEnv) != "" }

func setup() error {
	location := os.Getenv(GoToolEnv)
	if location == "" {
		return nil
	}
	root, err := runfilesRoot()
	if err != nil {
		return err
	}
	goBinary, err := filepath.Abs(filepath.Join(root, filepath.FromSlash(location)))
	if err != nil {
		return err
	}
	if _, err := os.Stat(goBinary); err != nil {
		return err
	}
	tmp := os.Getenv("TEST_TMPDIR")
	if tmp == "" {
		tmp = os.TempDir()
	}
	// rules_go's go command hashes the go.mod under BUILD_WORKSPACE_DIRECTORY around each run, and runs
	// `bazel mod tidy` when it changed: give it a go.mod that no test command touches.
	workspace := filepath.Join(tmp, "gotool-workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(workspace, "go.mod"), []byte("module gotool\n"), 0o644); err != nil {
		return err
	}
	goCommand = goBinary
	goFlags = "-mod=mod -modcacherw"
	env := map[string]string{
		"PATH":                      filepath.Dir(goBinary) + string(os.PathListSeparator) + os.Getenv("PATH"),
		"RUNFILES_DIR":              root,
		"BUILD_WORKSPACE_DIRECTORY": workspace,
		"GOENV":                     "off",
		"GOMODCACHE":                filepath.Join(tmp, "gomodcache"),
		"GOCACHE":                   filepath.Join(tmp, "gocache"),
		"GOPATH":                    filepath.Join(tmp, "gopath"),
		"GOFLAGS":                   goFlags,
	}
	for key, value := range env {
		if err := os.Setenv(key, value); err != nil {
			return err
		}
	}
	// The go command runs in the directory this names, not in the directory of its caller.
	return os.Unsetenv("BUILD_WORKING_DIRECTORY")
}

// ModuleRoot is the repository's root, which a test project replaces the SDK module with. testDir is the test
// package's directory relative to the root, such as "cmd/agents/tests".
func ModuleRoot(t *testing.T, testDir string) string {
	t.Helper()
	location := os.Getenv(ModuleAnchorEnv)
	if location == "" {
		up := strings.Repeat("../", strings.Count(filepath.ToSlash(testDir), "/")+1)
		root, err := filepath.Abs(filepath.FromSlash(up))
		if err != nil {
			t.Fatalf("find the module root: %v", err)
		}
		return root
	}
	root, err := runfilesRoot()
	if err != nil {
		t.Fatalf("find the runfiles: %v", err)
	}
	// The anchor's runfile links to the source file in the checkout.
	anchor, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(location)))
	if err != nil {
		t.Fatalf("resolve the module anchor %s: %v", location, err)
	}
	for dir := filepath.Dir(anchor); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		if filepath.Dir(dir) == dir {
			t.Fatalf("no go.mod above %s", anchor)
		}
	}
}

// Runfile is the path of a data dependency of a Bazel test: rootpath is its $(rootpath), relative to the runfiles
// root, under the workspace's name or, for another repository's file, its own.
func Runfile(t *testing.T, rootpath string) string {
	t.Helper()
	root, err := runfilesRoot()
	if err != nil {
		t.Fatalf("find the runfiles of %s: %v", rootpath, err)
	}
	for _, candidate := range []string{filepath.Join(root, "_main", rootpath), filepath.Join(root, rootpath)} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	t.Fatalf("%s is not a runfile of the test (runfiles at %s)", rootpath, root)
	return ""
}

// runfilesRoot is the test's runfiles directory.
func runfilesRoot() (string, error) {
	for _, name := range []string{"RUNFILES_DIR", "TEST_SRCDIR"} {
		if dir := os.Getenv(name); dir != "" {
			return dir, nil
		}
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if i := strings.Index(self, ".runfiles/"); i >= 0 {
		return self[:i+len(".runfiles")], nil
	}
	return self + ".runfiles", nil
}
