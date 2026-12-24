package tests

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/socket"
)

// serve answers the agent socket protocol on a Unix socket.
func serve(t *testing.T, workspace string) (string, *[]string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "env.sock")
	listener, err := net.Listen("unix", path)
	require.NoError(t, err)
	calls := &[]string{}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				line, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				var request struct {
					ID     int            `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				_ = json.Unmarshal([]byte(line), &request)
				*calls = append(*calls, request.Method)
				var result any
				switch request.Method {
				case "agent/initialize":
					result = map[string]any{"protocolVersion": 2, "workspace": workspace, "python": nil}
				case "sandbox/execute":
					command, _ := request.Params["command"].(string)
					if strings.Contains(command, "exit 4") {
						result = map[string]any{"exitCode": 4, "stdout": "", "stderr": "four"}
					} else {
						result = map[string]any{"exitCode": 0, "stdout": "socket out\n", "stderr": ""}
					}
				case "sandbox/readFile":
					result = map[string]any{"contentBase64": base64.StdEncoding.EncodeToString([]byte("content"))}
				default:
					result = map[string]any{}
				}
				reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
				_, _ = conn.Write(append(reply, '\n'))
			}()
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
	return path, calls
}

func TestSocketHandshakeAndExecute(t *testing.T) {
	path, calls := serve(t, "/workspace")
	s := socket.New(path)
	require.NoError(t, s.Start(context.Background(), sandbox.ProvisioningIdentity{}))
	assert.Equal(t, "/workspace", s.Workspace())
	result, err := s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "echo hi", TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "socket out\n", result.Stdout)
	result, err = s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "exit 4", TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 4, result.ExitCode)
	assert.Equal(t, "four", result.Stderr)
	assert.Contains(t, *calls, "agent/initialize")
	assert.Contains(t, *calls, "sandbox/execute")
}

func TestSocketReadFile(t *testing.T) {
	path, _ := serve(t, "/workspace")
	s := socket.New(path)
	result, err := s.ReadFile(context.Background(), sandbox.ReadFileRequest{Path: "/workspace/f", MaxBytes: 100})
	require.NoError(t, err)
	assert.Equal(t, "content", string(result.Content))
}

func TestSocketRefusesOtherProtocol(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.sock")
	listener, err := net.Listen("unix", path)
	require.NoError(t, err)
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		if _, err := reader.ReadString('\n'); err != nil {
			return
		}
		_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"workspace":"/w"}}` + "\n"))
	}()
	s := socket.New(path)
	err = s.Start(context.Background(), sandbox.ProvisioningIdentity{})
	assert.ErrorContains(t, err, "speaks protocol 1")
}

func TestSocketMissingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.sock")
	listener, err := net.Listen("unix", path)
	require.NoError(t, err)
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				line, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				var request struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
				}
				_ = json.Unmarshal([]byte(line), &request)
				result := map[string]any{"protocolVersion": 2, "workspace": "/w"}
				if request.Method == "sandbox/readFile" {
					result = map[string]any{"contentBase64": nil}
				}
				reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
				_, _ = conn.Write(append(reply, '\n'))
			}()
		}
	}()
	s := socket.New(path)
	_, err = s.ReadFile(context.Background(), sandbox.ReadFileRequest{Path: "/w/none", MaxBytes: 10})
	assert.ErrorIs(t, err, sandbox.ErrFileNotFound)
	_ = os.Remove(path)
}
