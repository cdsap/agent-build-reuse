package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/mcp"
)

func handleMCP(workingDir string, stdin io.Reader, stdout, stderr io.Writer) int {
	srv := &mcp.Server{
		WorkingDir: workingDir,
		ExecCLI: func(args []string, wd string, out, errOut io.Writer) int {
			return executeCLI(args, wd, strings.NewReader(""), out, errOut)
		},
	}
	if err := srv.Serve(stdin, stdout); err != nil {
		fmt.Fprintln(stderr, "MCP server error:", err)
		return 1
	}
	return 0
}
