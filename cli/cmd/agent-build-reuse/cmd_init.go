package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/cli"
	"github.com/cdsap/agent-build-reuse/cli/internal/onboarding"
)

func handleInit(args []string, workingDir string, stdout, stderr io.Writer) int {
	opts := onboarding.InitOptions{
		WorkingDir:      workingDir,
		RepositoryID:    cli.FlagValue(args, "--repo"),
		Backend:         cli.FlagValue(args, "--backend"),
		RemoteURL:       cli.FlagValue(args, "--remote"),
		CLIVersion:      cli.FlagValue(args, "--cli-version"),
		JavaMajor:       cli.FlagValue(args, "--java-major"),
		Tasks:           cli.FlagValue(args, "--tasks"),
		CIWorkflowPath:  cli.FlagValue(args, "--ci-path"),
		AgentGuidePath:  cli.FlagValue(args, "--agent-guide-path"),
		WriteCI:         cli.HasFlag(args, "--write-ci"),
		WriteAgentGuide: cli.HasFlag(args, "--write-agent-guide"),
		InstallHooks:    cli.HasFlag(args, "--install-hooks"),
		Force:           cli.HasFlag(args, "--force"),
		DryRun:          cli.HasFlag(args, "--dry-run"),
	}
	// If no action flag was explicitly selected, default to --dry-run previewing both templates.
	if !opts.WriteCI && !opts.WriteAgentGuide && !opts.InstallHooks {
		opts.WriteCI = true
		opts.WriteAgentGuide = true
		opts.DryRun = true
	}

	res, err := onboarding.Run(opts)
	if err != nil {
		fmt.Fprintln(stderr, "Init failed:", err)
		return 1
	}

	fmt.Fprintf(stdout, "Detected project: repo=%s gradle=%s java=%s android=%v tasks=%q\n",
		res.Detected.RepositoryID, res.Detected.GradleVersion, res.Detected.JavaMajor, res.Detected.IsAndroid, res.Detected.DefaultTasks)
	fmt.Fprintf(stdout, "Selected backend: %s (remote=%s)\n", res.Backend, res.RemoteURL)

	if len(res.WrittenFiles) > 0 {
		fmt.Fprintf(stdout, "Written files:\n  - %s\n", strings.Join(res.WrittenFiles, "\n  - "))
	}
	if len(res.SkippedFiles) > 0 {
		fmt.Fprintf(stdout, "Skipped files:\n  - %s\n", strings.Join(res.SkippedFiles, "\n  - "))
	}
	if len(res.InstalledHooks) > 0 {
		fmt.Fprintf(stdout, "Installed Git hooks: %s\n", strings.Join(res.InstalledHooks, ", "))
	}
	if len(res.PlannedActions) > 0 {
		fmt.Fprintf(stdout, "Dry-run planned actions (pass --write-ci / --write-agent-guide / --install-hooks to apply):\n  - %s\n",
			strings.Join(res.PlannedActions, "\n  - "))
	}
	return 0
}
