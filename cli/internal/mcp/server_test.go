package mcp

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestMCPServerInitializeListAndToolCalls(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "Cargo.toml"), []byte("[package]\nname = \"demo\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var capturedArgs []string
	srv := &Server{
		WorkingDir: ws,
		ExecCLI: func(args []string, workingDir string, stdout, stderr io.Writer) int {
			capturedArgs = append([]string(nil), args...)
			_, _ = io.WriteString(stdout, "ok: "+strings.Join(args, " "))
			return 0
		},
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"abr_doctor","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"abr_keygen","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"abr_capture","arguments":{"buildSystem":"xcode","includeCompilationCache":true,"bundleShards":16,"compression":"auto","publishCheckpoint":true,"bindCommit":"HEAD"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"unknown/method"}`,
		`{not-valid-json`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := srv.Serve(strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	// 8 responses (notification emits nothing)
	if len(lines) != 8 {
		t.Fatalf("expected 8 JSON-RPC responses, got %d:\n%s", len(lines), out.String())
	}

	var respInit map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &respInit); err != nil {
		t.Fatal(err)
	}
	resInit := respInit["result"].(map[string]any)
	if resInit["protocolVersion"] != ProtocolVersion {
		t.Fatalf("unexpected protocolVersion: %v", resInit["protocolVersion"])
	}

	var respTools map[string]any
	_ = json.Unmarshal([]byte(lines[2]), &respTools)
	tools := respTools["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 6 {
		t.Fatalf("expected 6 MCP tools, got %d", len(tools))
	}

	// abr_doctor detected rust
	var respDoctor rpcResponse
	if err := json.Unmarshal([]byte(lines[3]), &respDoctor); err != nil {
		t.Fatal(err)
	}
	docBytes, _ := json.Marshal(respDoctor.Result)
	var docRes toolCallResult
	_ = json.Unmarshal(docBytes, &docRes)
	if len(docRes.Content) != 1 || !strings.Contains(docRes.Content[0].Text, `"buildSystem": "rust"`) {
		t.Fatalf("expected abr_doctor to detect rust, got: %s", lines[3])
	}

	// abr_keygen returned valid Ed25519 key prefixes
	if !strings.Contains(lines[4], model.Ed25519PrivateKeyPrefix) || !strings.Contains(lines[4], model.Ed25519PublicKeyPrefix) {
		t.Fatalf("expected abr_keygen to return Ed25519 keys, got: %s", lines[4])
	}

	// abr_capture delegated with stacked compilation cache flags
	joined := strings.Join(capturedArgs, " ")
	for _, want := range []string{"project-state capture", "--auto-discover-xcode", "--include-compilation-cache", "--bundle-shards 16", "--compression auto", "--publish-checkpoint", "--bind-commit HEAD"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected abr_capture args to contain %q, got: %s", want, joined)
		}
	}

	// Unknown method -> -32601
	if !strings.Contains(lines[6], "-32601") {
		t.Fatalf("expected -32601 for unknown method, got: %s", lines[6])
	}
	// Parse error -> -32700
	if !strings.Contains(lines[7], "-32700") {
		t.Fatalf("expected -32700 for parse error, got: %s", lines[7])
	}
}

func TestMCPCaptureGoNode(t *testing.T) {
	for _, bs := range []string{"go", "node"} {
		var captured []string
		srv := &Server{WorkingDir: t.TempDir(), ExecCLI: func(args []string, _ string, _, _ io.Writer) int { captured = append([]string{}, args...); return 0 }}
		srv.callTool("abr_capture", map[string]any{"buildSystem": bs})
		args := strings.Join(captured, " ")
		if !strings.Contains(args, "--build-system "+bs) || !strings.Contains(args, "--auto-discover-"+bs) {
			t.Fatal(args)
		}
	}
}
