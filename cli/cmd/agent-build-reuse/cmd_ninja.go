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

func handleNinja(args []string, workingDir string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: agent-build-reuse ninja [info|normalize-mtimes] [options]")
		return 1
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "info":
		cmakeVer := cli.DetectCMakeVersion()
		ninjaVer := cli.DetectNinjaVersion()
		ccVer := cli.DetectCompilerVersion()
		buildRel := cli.FlagValueOr(rest, "--build-dir", "build")
		fmt.Fprintf(stdout, "Host: os=%s arch=%s\n", runtime.GOOS, runtime.GOARCH)
		if cmakeVer != "" {
			fmt.Fprintf(stdout, "CMake: version=%s\n", cmakeVer)
		} else {
			fmt.Fprintln(stdout, "CMake: not found")
		}
		if ninjaVer != "" {
			fmt.Fprintf(stdout, "Ninja: version=%s\n", ninjaVer)
		} else {
			fmt.Fprintln(stdout, "Ninja: not found")
		}
		if ccVer != "" {
			fmt.Fprintf(stdout, "Compiler: %s\n", ccVer)
		}
		if paths, err := projectstate.DiscoverNinjaPaths(workingDir, buildRel); err == nil {
			fmt.Fprintf(stdout, "CMake/Ninja build paths (%s): %s\n", buildRel, strings.Join(paths, ", "))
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
		fmt.Fprintf(stderr, "Unknown ninja subcommand: %s\n", sub)
		return 1
	}
}
