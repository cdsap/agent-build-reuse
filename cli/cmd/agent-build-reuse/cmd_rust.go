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

func handleRust(args []string, workingDir string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: agent-build-reuse rust [info|normalize-mtimes] [options]")
		return 1
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "info":
		rustVer := cli.DetectRustVersion()
		cargoVer := cli.DetectCargoVersion()
		targetRel := cli.FlagValueOr(rest, "--target-dir", "target")
		fmt.Fprintf(stdout, "Host: os=%s arch=%s\n", runtime.GOOS, runtime.GOARCH)
		if rustVer != "" {
			fmt.Fprintf(stdout, "Rustc: version=%s\n", rustVer)
		} else {
			fmt.Fprintln(stdout, "Rustc: not found")
		}
		if cargoVer != "" {
			fmt.Fprintf(stdout, "Cargo: version=%s\n", cargoVer)
		} else {
			fmt.Fprintln(stdout, "Cargo: not found")
		}
		if paths, err := projectstate.DiscoverRustPaths(workingDir, targetRel); err == nil {
			fmt.Fprintf(stdout, "Cargo target paths (%s): %s\n", targetRel, strings.Join(paths, ", "))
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
		fmt.Fprintf(stderr, "Unknown rust subcommand: %s\n", sub)
		return 1
	}
}
