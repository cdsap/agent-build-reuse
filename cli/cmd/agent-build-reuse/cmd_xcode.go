package main

import (
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/cli"
	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
)

func handleXcode(args []string, workingDir string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: agent-build-reuse xcode [info|normalize-mtimes] [options]")
		return 1
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "info":
		xcVer, xcBuild := cli.DetectXcodeVersion()
		swiftVer := cli.DetectSwiftVersion()
		ddRel := cli.FlagValueOr(rest, "--derived-data-path", ".abr-derived-data")
		fmt.Fprintf(stdout, "Host: os=%s arch=%s\n", runtime.GOOS, runtime.GOARCH)
		if xcVer != "" {
			fmt.Fprintf(stdout, "Xcode: version=%s build=%s\n", xcVer, xcBuild)
		} else {
			fmt.Fprintln(stdout, "Xcode: not installed (or CommandLineTools active)")
		}
		if swiftVer != "" {
			fmt.Fprintf(stdout, "Swift: version=%s\n", swiftVer)
		} else {
			fmt.Fprintln(stdout, "Swift: not found")
		}
		if out, err := exec.Command("xcodebuild", "-showsdks").Output(); err == nil {
			var sdks []string
			for _, line := range strings.Split(string(out), "\n") {
				if idx := strings.Index(line, "-sdk "); idx >= 0 {
					sdks = append(sdks, strings.TrimSpace(line[idx+len("-sdk "):]))
				}
			}
			if len(sdks) > 0 {
				fmt.Fprintf(stdout, "SDKs: %s\n", strings.Join(sdks, ", "))
			}
		}
		if spmPaths, err := projectstate.DiscoverSwiftPMPaths(workingDir); err == nil {
			qErr := projectstate.CheckXcodeQuiescence(filepath.Join(workingDir, ".build"))
			fmt.Fprintf(stdout, "SwiftPM paths: %s (quiesced=%v)\n", strings.Join(spmPaths, ", "), qErr == nil)
		}
		if xcPaths, err := projectstate.DiscoverXcodePaths(workingDir, ddRel); err == nil {
			qErr := projectstate.CheckXcodeQuiescence(filepath.Join(workingDir, filepath.FromSlash(ddRel)))
			fmt.Fprintf(stdout, "Xcode DerivedData paths (%s): %s (quiesced=%v)\n", ddRel, strings.Join(xcPaths, ", "), qErr == nil)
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
		fmt.Fprintf(stderr, "Unknown xcode subcommand: %s\n", sub)
		return 1
	}
}
