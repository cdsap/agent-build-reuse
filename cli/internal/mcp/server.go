package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/onboarding"
)

const ProtocolVersion = "2024-11-05"

// CLIExecutor runs an agent-build-reuse CLI subcommand inside workingDir and returns exit code + output.
type CLIExecutor func(args []string, workingDir string, stdout, stderr io.Writer) int

// Server implements a zero-dependency JSON-RPC 2.0 MCP stdio server for coding agents.
type Server struct {
	WorkingDir string
	ExecCLI    CLIExecutor
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type toolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

// Serve reads newline-delimited JSON-RPC 2.0 messages from in and writes responses to out.
func (s *Server) Serve(in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(out)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			if wErr := enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			}); wErr != nil {
				return wErr
			}
			continue
		}
		resp := s.handleRequest(req)
		if resp == nil {
			continue // notification without ID
		}
		if wErr := enc.Encode(resp); wErr != nil {
			return wErr
		}
	}
	return scanner.Err()
}

func (s *Server) handleRequest(req rpcRequest) *rpcResponse {
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"

	switch req.Method {
	case "initialize":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": ProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]string{
					"name":    "agent-build-reuse",
					"version": model.CLIVersion,
				},
			},
		}
	case "notifications/initialized":
		return nil
	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": toolCatalog(),
			},
		}
	case "tools/call":
		var params toolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid params: " + err.Error()},
			}
		}
		res := s.callTool(params.Name, params.Arguments)
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: res}
	default:
		if isNotification {
			return nil
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
}

func toolCatalog() []toolDefinition {
	return []toolDefinition{
		{
			Name:        "abr_doctor",
			Description: "Inspect the workspace build system (Gradle, Xcode, SwiftPM, Rust, CMake/Ninja), Git HEAD/tree identity, and repository metadata.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"workingDir": map[string]any{"type": "string", "description": "Optional workspace path override"},
				},
			},
		},
		{
			Name:        "abr_session_status",
			Description: "Inspect the active or latest agent-build-reuse session and tracked build invocations.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"workingDir": map[string]any{"type": "string", "description": "Optional workspace path override"},
				},
			},
		},
		{
			Name:        "abr_run",
			Description: "Run a build command through agent-build-reuse tracking (stages outputs locally without writing to shared CI remote cache).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"command"},
				"properties": map[string]any{
					"workingDir": map[string]any{"type": "string", "description": "Optional workspace path override"},
					"command": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Command and arguments, e.g. [\"./gradlew\", \":app:assemble\"]",
					},
				},
			},
		},
		{
			Name:        "abr_capture",
			Description: "Capture verified build outputs into sharded archives and optionally publish & bind a signed checkpoint to HEAD.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"workingDir":              map[string]any{"type": "string"},
					"buildSystem":             map[string]any{"type": "string", "enum": []string{"gradle", "xcode", "swiftpm", "rust", "ninja", "go", "node"}},
					"profile":                 map[string]any{"type": "string", "enum": []string{"outputs-only", "incremental-experimental"}},
					"remote":                  map[string]any{"type": "string", "description": "Optional Cloud Run URL or gs:///s3:// bucket URI"},
					"bundleShards":            map[string]any{"type": "integer", "description": "Number of parallel archive shards (default 16)"},
					"compression":             map[string]any{"type": "string", "enum": []string{"auto", "fast", "none"}},
					"derivedDataPath":         map[string]any{"type": "string", "description": "Xcode DerivedData relative path (default .abr-derived-data)"},
					"includeCompilationCache": map[string]any{"type": "boolean", "description": "Include Xcode 26 CompilationCache.noindex for stacked llbuild+CAS reuse"},
					"publishCheckpoint":       map[string]any{"type": "boolean"},
					"bindCommit":              map[string]any{"type": "string", "description": "Git ref to bind (e.g. HEAD)"},
				},
			},
		},
		{
			Name:        "abr_restore_preview",
			Description: "Check or restore a verified checkpoint for a Git commit (fail-open).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"workingDir":        map[string]any{"type": "string"},
					"commit":            map[string]any{"type": "string", "description": "Git commit ref (default HEAD)"},
					"remote":            map[string]any{"type": "string"},
					"buildSystem":       map[string]any{"type": "string"},
					"profile":           map[string]any{"type": "string"},
					"fallbackAncestors": map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "abr_keygen",
			Description: "Generate a fresh asymmetric Ed25519 signing keypair for zero-secret fork-safe CI verification.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
}

func (s *Server) callTool(name string, args map[string]any) toolCallResult {
	wd := s.WorkingDir
	if rawWD := strArg(args, "workingDir"); rawWD != "" {
		wd = rawWD
	}

	switch name {
	case "abr_doctor":
		info := onboarding.DetectProject(wd)
		var headSHA, treeSHA string
		if srcState, err := gitid.NewWorkingTreeIdentity(wd).ComputeSourceState(nil); err == nil {
			if srcState.HeadCommitSHA != nil {
				headSHA = *srcState.HeadCommitSHA
			}
			if srcState.GitTreeSHA != nil {
				treeSHA = *srcState.GitTreeSHA
			}
		}
		payload := map[string]any{
			"workingDir":    wd,
			"repositoryId":  info.RepositoryID,
			"buildSystem":   info.BuildSystem,
			"defaultTasks":  info.DefaultTasks,
			"gradleVersion": info.GradleVersion,
			"isAndroid":     info.IsAndroid,
			"headCommitSha": headSHA,
			"headTreeSha":   treeSHA,
			"cliVersion":    model.CLIVersion,
		}
		b, _ := json.MarshalIndent(payload, "", "  ")
		return toolCallResult{Content: []toolContent{{Type: "text", Text: string(b)}}}

	case "abr_keygen":
		priv, pub, err := model.GenerateEd25519Keypair()
		if err != nil {
			return toolError("keygen failed: " + err.Error())
		}
		b, _ := json.MarshalIndent(map[string]string{
			"algorithm":  "ed25519",
			"privateKey": priv,
			"publicKey":  pub,
		}, "", "  ")
		return toolCallResult{Content: []toolContent{{Type: "text", Text: string(b)}}}

	case "abr_session_status":
		return s.runCLI(wd, []string{"session", "status"})

	case "abr_run":
		cmdSlice := strSliceArg(args, "command")
		if len(cmdSlice) == 0 {
			return toolError("command array must be non-empty")
		}
		cliArgs := append([]string{"run", "--"}, cmdSlice...)
		return s.runCLI(wd, cliArgs)

	case "abr_capture":
		info := onboarding.DetectProject(wd)
		bs := strArg(args, "buildSystem")
		if bs == "" {
			bs = info.BuildSystem
		}
		profile := strArg(args, "profile")
		if profile == "" {
			profile = "outputs-only"
		}
		cliArgs := []string{"project-state", "capture", "--profile", profile, "--build-system", bs}
		switch bs {
		case "gradle":
			cliArgs = append(cliArgs, "--auto-discover-gradle")
		case "xcode":
			dd := strArg(args, "derivedDataPath")
			if dd == "" {
				dd = ".abr-derived-data"
			}
			cliArgs = append(cliArgs, "--auto-discover-xcode", "--derived-data-path", dd)
			if boolArg(args, "includeCompilationCache") {
				cliArgs = append(cliArgs, "--include-compilation-cache")
			}
		case "swiftpm":
			cliArgs = append(cliArgs, "--auto-discover-swiftpm")
		case "go", "node":
			cliArgs = append(cliArgs, "--auto-discover-"+bs)
		case "rust":
			cliArgs = append(cliArgs, "--auto-discover-rust")
		case "ninja":
			cliArgs = append(cliArgs, "--auto-discover-ninja")
		}
		shards := intArg(args, "bundleShards", 16)
		if shards > 0 {
			cliArgs = append(cliArgs, "--bundle-shards", fmt.Sprintf("%d", shards))
		}
		if comp := strArg(args, "compression"); comp != "" {
			cliArgs = append(cliArgs, "--compression", comp)
		}
		if remote := strArg(args, "remote"); remote != "" {
			cliArgs = append(cliArgs, "--remote", remote)
		}
		if boolArg(args, "publishCheckpoint") {
			cliArgs = append(cliArgs, "--publish-checkpoint")
		}
		if bind := strArg(args, "bindCommit"); bind != "" {
			cliArgs = append(cliArgs, "--bind-commit", bind)
		}
		return s.runCLI(wd, cliArgs)

	case "abr_restore_preview":
		commit := strArg(args, "commit")
		if commit == "" {
			commit = "HEAD"
		}
		cliArgs := []string{"restore", "--commit", commit}
		if remote := strArg(args, "remote"); remote != "" {
			cliArgs = append(cliArgs, "--remote", remote)
		}
		if bs := strArg(args, "buildSystem"); bs != "" {
			cliArgs = append(cliArgs, "--build-system", bs)
		}
		if profile := strArg(args, "profile"); profile != "" {
			cliArgs = append(cliArgs, "--profile", profile)
		}
		if fa := intArg(args, "fallbackAncestors", 0); fa > 0 {
			cliArgs = append(cliArgs, "--fallback-ancestors", fmt.Sprintf("%d", fa))
		}
		return s.runCLI(wd, cliArgs)

	default:
		return toolError("unknown tool: " + name)
	}
}

func (s *Server) runCLI(wd string, args []string) toolCallResult {
	if s.ExecCLI == nil {
		return toolError("CLI executor not configured")
	}
	var stdout, stderr bytes.Buffer
	code := s.ExecCLI(args, wd, &stdout, &stderr)
	out := strings.TrimSpace(stdout.String())
	errOut := strings.TrimSpace(stderr.String())
	combined := out
	if errOut != "" {
		if combined != "" {
			combined += "\n"
		}
		combined += errOut
	}
	if combined == "" {
		combined = fmt.Sprintf("exit code %d", code)
	}
	return toolCallResult{
		Content: []toolContent{{Type: "text", Text: combined}},
		IsError: code != 0,
	}
}

func toolError(msg string) toolCallResult {
	return toolCallResult{
		Content: []toolContent{{Type: "text", Text: msg}},
		IsError: true,
	}
}

func strArg(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func boolArg(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, ok := m[key]
	if !ok {
		return false
	}
	b, _ := v.(bool)
	return b
}

func intArg(m map[string]any, key string, fallback int) int {
	if m == nil {
		return fallback
	}
	v, ok := m[key]
	if !ok || v == nil {
		return fallback
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return fallback
	}
}

func strSliceArg(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, elem := range arr {
		if s, ok := elem.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
