package main

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/cli"
	"github.com/cdsap/agent-build-reuse/cli/internal/hooks"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func handleHooks(args []string, workingDir, stateDir string, sessionStore *store.FileSessionStore, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return 1
	}
	sub, rest := args[0], args[1:]
	repoID := cli.RepoIDFromDir(workingDir)
	namespace := cli.FlagValueOr(rest, "--namespace", "default")
	policy := hooks.PolicyBestEffort
	if cli.HasFlag(rest, "--strict") {
		policy = hooks.PolicyStrict
	}
	mgr := hooks.NewGitHooksManager(workingDir, "agent-build-reuse")
	handlers := hooks.NewGitHookHandlers(workingDir, stateDir)
	sessionID := resolveSessionID(cli.FlagValue(rest, "--session"), repoID, cli.RepoIDFromDir(workingDir), sessionStore)

	switch sub {
	case "install":
		installed, err := mgr.Install(nil)
		if err != nil {
			fmt.Fprintln(stderr, "Failed installing hooks:", err)
			return 1
		}
		dir, _ := mgr.ResolveHooksDir()
		fmt.Fprintf(stdout, "Installed Git hooks in %s: %s\n", dir, strings.Join(installed, ", "))
		return 0

	case "uninstall":
		removed, err := mgr.Uninstall(nil)
		if err != nil {
			fmt.Fprintln(stderr, "Failed uninstalling hooks:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Uninstalled Git hooks: %s\n", strings.Join(removed, ", "))
		return 0

	case "pre-commit":
		res := handlers.HandlePreCommit(sessionID, repoID, namespace, cli.FlagValues(rest, "--validate"), policy)
		fmt.Fprintf(stdout, "pre-commit: %s\n", res.Status)
		return res.ExitCode

	case "post-commit":
		res := handlers.HandlePostCommit(policy)
		fmt.Fprintf(stdout, "post-commit: %s\n", res.Status)
		return res.ExitCode

	case "pre-push":
		var lines []string
		if stdin != nil {
			sc := bufio.NewScanner(stdin)
			for sc.Scan() {
				lines = append(lines, sc.Text())
			}
		}
		updates := hooks.ParsePushStdinLines(lines)
		res := handlers.HandlePrePush(repoID, namespace, updates, policy)
		fmt.Fprintf(stdout, "pre-push: %s bound=%d declined=%v\n", res.Status, len(res.BoundCommits), res.DeclinedRefs)
		return res.ExitCode

	default:
		fmt.Fprintf(stderr, "Unknown hooks subcommand: %s\n", sub)
		return 1
	}
}
