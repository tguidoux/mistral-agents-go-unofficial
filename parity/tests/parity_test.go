//go:build parity

// Package tests runs every parity scenario on the Python oracle and on the Go port, against the same scripted fake
// Mistral API, and compares the normalized traces: the requests each SDK sent, the events it gave, the turn records
// and the errors. Run it with parity/run.sh, or `go test -tags parity ./parity/...` once the oracle exists.
package tests

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// root is the parity directory.
func root(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the parity directory")
	}
	return filepath.Dir(filepath.Dir(file))
}

// oraclePython is the Python with mistralai-agents and mistralai-vibe-harness installed: $PARITY_PYTHON, or the
// venv parity/run.sh creates.
func oraclePython(t *testing.T, dir string) string {
	if python := os.Getenv("PARITY_PYTHON"); python != "" {
		return python
	}
	python := filepath.Join(dir, ".venv", "bin", "python")
	if _, err := os.Stat(python); err != nil {
		t.Skipf("no parity oracle at %s: run parity/run.sh, or set PARITY_PYTHON", python)
	}
	return python
}

// The scenarios, each with its fake server script in parity/scenarios/<name>.json.
func scenarios(t *testing.T, dir string) []string {
	matches, err := filepath.Glob(filepath.Join(dir, "scenarios", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, match := range matches {
		names = append(names, strings.TrimSuffix(filepath.Base(match), ".json"))
	}
	sort.Strings(names)
	return names
}

func TestParity(t *testing.T) {
	dir := root(t)
	python := oraclePython(t, dir)
	work := filepath.Join(dir, ".work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	goDriver := filepath.Join(work, "parity-go")
	build := exec.Command("go", "build", "-o", goDriver, "./parity/go")
	build.Dir = filepath.Dir(dir)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./parity/go: %v\n%s", err, out)
	}
	only := os.Getenv("PARITY_SCENARIO")
	for _, name := range scenarios(t, dir) {
		if only != "" && only != name {
			continue
		}
		t.Run(name, func(t *testing.T) {
			pyTrace := runScenario(t, dir, python, "py", name, python, filepath.Join(dir, "python", "run_scenario.py"),
				name)
			goTrace := runScenario(t, dir, python, "go", name, goDriver, name)
			compare(t, filepath.Join(work, name), pyTrace, goTrace)
		})
	}
}

// runScenario starts a fake server for the scenario, runs the driver against it and returns the normalized
// trace: {"requests": [...], "events": [...], "results": [...], "errors": [...]}.
func runScenario(t *testing.T, dir, python, side, name string, command ...string) any {
	t.Helper()
	work := filepath.Join(dir, ".work", name+"-"+side)
	_ = os.RemoveAll(work)
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	portFile, logFile := filepath.Join(work, "port"), filepath.Join(work, "requests.jsonl")
	server := exec.Command(python, filepath.Join(dir, "fake_server.py"), portFile, logFile,
		filepath.Join(dir, "scenarios", name+".json"))
	server.Stderr = os.Stderr
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
	port := waitForPort(t, portFile)

	driver := exec.Command(command[0], command[1:]...)
	driver.Env = append(os.Environ(), "MISTRAL_API_KEY=fake", "MISTRAL_API_URL=http://127.0.0.1:"+port,
		"AGENTS_SDK_EXPERIMENTAL_WARNINGS=0")
	var stdout, stderr bytes.Buffer
	driver.Stdout, driver.Stderr = &stdout, &stderr
	if err := driver.Run(); err != nil {
		t.Fatalf("%s driver: %v\n%s", side, err, stderr.String())
	}
	_ = os.WriteFile(filepath.Join(work, "stderr.txt"), stderr.Bytes(), 0o644)
	var trace map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &trace); err != nil {
		t.Fatalf("%s driver printed no trace: %v\n%s\n%s", side, err, stdout.String(), stderr.String())
	}
	trace["requests"] = readRequests(t, logFile)
	return normalize(trace)
}

func waitForPort(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			return strings.TrimSpace(string(data))
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the fake server did not start")
	return ""
}

func readRequests(t *testing.T, path string) []any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return []any{}
	}
	requests := []any{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var request any
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatal(err)
		}
		requests = append(requests, request)
	}
	return requests
}

var (
	uuidPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	// idKeys hold generated ids: each distinct value becomes <key:N>, numbered by first appearance.
	idKeys = map[string]bool{"tool_call_id": true, "id": true, "session_id": true, "turn_id": true, "cursor": true,
		"entry_id": true, "callback_id": true}
)

// normalize replaces generated ids by placeholders numbered by first appearance, so that two runs compare equal
// when they made the same calls in the same order.
func normalize(trace any) any {
	ids := map[string]string{}
	counts := map[string]int{}
	placeholder := func(kind, value string) string {
		if existing, ok := ids[value]; ok {
			return existing
		}
		counts[kind]++
		ids[value] = fmt.Sprintf("<%s:%d>", kind, counts[kind])
		return ids[value]
	}
	var walk func(key string, value any) any
	walk = func(key string, value any) any {
		switch v := value.(type) {
		case map[string]any:
			// Walk keys in a fixed order so that the numbering does not depend on map iteration.
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				v[k] = walk(k, v[k])
			}
			return v
		case []any:
			for i := range v {
				v[i] = walk(key, v[i])
			}
			return v
		case string:
			if idKeys[key] && v != "" {
				return placeholder("id", v)
			}
			return uuidPattern.ReplaceAllStringFunc(v, func(match string) string { return placeholder("id", match) })
		}
		return value
	}
	return walk("", trace)
}

func compare(t *testing.T, prefix string, pyTrace, goTrace any) {
	t.Helper()
	pyJSON, _ := json.MarshalIndent(pyTrace, "", "  ")
	goJSON, _ := json.MarshalIndent(goTrace, "", "  ")
	_ = os.WriteFile(prefix+".py.json", pyJSON, 0o644)
	_ = os.WriteFile(prefix+".go.json", goJSON, 0o644)
	if bytes.Equal(pyJSON, goJSON) {
		return
	}
	t.Errorf("the traces differ (diff %s.py.json %s.go.json):\n%s", prefix, prefix, firstDifference(pyJSON, goJSON))
}

// firstDifference shows the lines around the first line that differs.
func firstDifference(a, b []byte) string {
	left, right := strings.Split(string(a), "\n"), strings.Split(string(b), "\n")
	i := 0
	for i < len(left) && i < len(right) && left[i] == right[i] {
		i++
	}
	window := func(lines []string) string {
		start, end := max(0, i-6), min(len(lines), i+6)
		var b strings.Builder
		for j := start; j < end; j++ {
			marker := "  "
			if j == i {
				marker = "> "
			}
			line := lines[j]
			if len(line) > 300 {
				line = line[:300] + "…"
			}
			b.WriteString(marker + line + "\n")
		}
		return b.String()
	}
	return fmt.Sprintf("--- python (line %d)\n%s--- go\n%s", i+1, window(left), window(right))
}
