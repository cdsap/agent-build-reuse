package main

import (
	"fmt"
	"io"
	"runtime"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/cli"
	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
)

func handleGoNode(ecosystem string, args []string, workingDir string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "Usage: agent-build-reuse %s [info|normalize-mtimes] [options]\n", ecosystem)
		return 1
	}
	switch args[0] {
	case "info":
		var version string
		var paths []string
		var err error
		if ecosystem == "go" {
			version = cli.DetectGoVersion()
			paths, err = projectstate.DiscoverGoPaths(workingDir, cli.FlagValue(args[1:], "--go-cache-dir"))
		} else {
			version = cli.DetectNodeVersion()
			paths, err = projectstate.DiscoverNodePaths(workingDir)
		}
		if version == "" {
			version = "not found"
		}
		fmt.Fprintf(stdout, "Host: os=%s arch=%s\n%s: version=%s\n", runtime.GOOS, runtime.GOARCH, ecosystem, version)
		if err != nil {
			fmt.Fprintf(stdout, "Reusable paths unavailable: %v\n", err)
		} else {
			fmt.Fprintf(stdout, "Reusable paths: %s\n", strings.Join(paths, ", "))
		}
		return 0
	case "normalize-mtimes":
		n, err := gitid.NormalizeGitMtimes(workingDir)
		if err != nil {
			fmt.Fprintln(stderr, "Failed normalizing Git mtimes:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Normalized Git tracked file mtimes: %d file(s)\n", n)
		return 0
	default:
		fmt.Fprintf(stderr, "Unknown %s subcommand: %s\n", ecosystem, args[0])
		return 1
	}
}
