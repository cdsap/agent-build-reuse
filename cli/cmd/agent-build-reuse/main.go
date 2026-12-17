package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func main() {
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(executeCLI(os.Args[1:], wd, os.Stdin, os.Stdout, os.Stderr))
}

func executeCLI(args []string, workingDir string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}
	stateDir := filepath.Join(workingDir, ".agent-build-reuse")
	sessionStore := store.NewFileSessionStore(filepath.Join(stateDir, "sessions"))
	journalStore := store.NewFileInvocationJournalStore(filepath.Join(stateDir, "journal"))

	switch args[0] {
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "agent-build-reuse %s (schema v%d)\n", model.CLIVersion, model.SchemaVersionV1)
		return 0
	case "session":
		return handleSession(args[1:], workingDir, sessionStore, journalStore, stdout, stderr)
	case "run":
		return handleRun(args[1:], workingDir, sessionStore, journalStore, stderr)
	case "gc":
		return handleGC(args[1:], stateDir, stdout, stderr)
	case "checkpoint":
		return handleCheckpoint(args[1:], workingDir, stateDir, sessionStore, stdout, stderr)
	case "project-state":
		return handleProjectState(args[1:], workingDir, stateDir, stdout, stderr)
	case "hooks":
		return handleHooks(args[1:], workingDir, stateDir, sessionStore, stdin, stdout, stderr)
	case "agent-event":
		return handleAgentEvent(args[1:], workingDir, stateDir, sessionStore, stdout, stderr)
	case "restore":
		return handleCiRestore(args[1:], workingDir, stateDir, stdout)
	case "test-evidence":
		return handleTestEvidence(args[1:], workingDir, stateDir, stdout, stderr)
	case "init":
		return handleInit(args[1:], workingDir, stdout, stderr)
	case "xcode":
		return handleXcode(args[1:], workingDir, stdout, stderr)
	case "go", "node":
		return handleGoNode(args[0], args[1:], workingDir, stdout, stderr)
	case "rust":
		return handleRust(args[1:], workingDir, stdout, stderr)
	case "ninja":
		return handleNinja(args[1:], workingDir, stdout, stderr)
	case "keygen":
		return handleKeygen(args[1:], stdout, stderr)
	case "mcp":
		return handleMCP(workingDir, stdin, stdout, stderr)
	case "doctor":
		return handleDoctor(args[1:], workingDir, stateDir, stdout, stderr)
	default:
		printUsage(stdout)
		return 1
	}
}

func resolveSessionID(explicit, repoID, fallbackRepoID string, ss *store.FileSessionStore) string {
	if explicit != "" {
		return explicit
	}
	if latest, err := ss.LatestSession(repoID); err == nil && latest != nil && latest.FinishedAt == nil {
		return latest.SessionID
	}
	if fallbackRepoID != "" && fallbackRepoID != repoID {
		if latest, err := ss.LatestSession(fallbackRepoID); err == nil && latest != nil && latest.FinishedAt == nil {
			return latest.SessionID
		}
	}
	return "default"
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `agent-build-reuse %s (schema v%d)
Usage:
  agent-build-reuse session [start|status|end]
  agent-build-reuse run [--session <id>] -- ./gradlew ...
  agent-build-reuse checkpoint [create|inspect|promote|publish] [options]
  agent-build-reuse project-state [capture|inspect|restore] [options]
  agent-build-reuse hooks [install|uninstall|pre-commit|post-commit|pre-push] [options]
  agent-build-reuse agent-event --adapter [codex|claude-code] --event [STOP|...]
  agent-build-reuse restore --commit <sha> [--remote <url>] [--profile outputs-only]
  agent-build-reuse test-evidence [capture|verify|export-init-script|export-apple-skip-args|export-go-skip-args] [options]
  agent-build-reuse init [--backend cloudrun|gcs|s3] [--remote <url>] [--write-ci] [--write-agent-guide] [--install-hooks]
  agent-build-reuse xcode [info|normalize-mtimes] [options]
  agent-build-reuse go [info|normalize-mtimes] [options]
  agent-build-reuse node [info|normalize-mtimes] [options]
  agent-build-reuse rust [info|normalize-mtimes] [options]
  agent-build-reuse ninja [info|normalize-mtimes] [options]
  agent-build-reuse keygen [--json]
  agent-build-reuse mcp
  agent-build-reuse gc [--older-than 7d] [--dry-run] [--json] [--store-dir <path> | --remote <gs://...|s3://...>]
  agent-build-reuse doctor [--remote <url>] [--json]
  agent-build-reuse version
`, model.CLIVersion, model.SchemaVersionV1)
}
