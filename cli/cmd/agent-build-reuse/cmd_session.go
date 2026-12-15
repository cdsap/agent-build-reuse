package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/cli"
	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/runner"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func handleSession(args []string, workingDir string, sessionStore *store.FileSessionStore, journalStore *store.FileInvocationJournalStore, stdout, stderr io.Writer) int {
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	repoID := cli.RepoIDFromDir(workingDir)
	switch sub {
	case "start":
		id := gitid.NewWorkingTreeIdentity(workingDir)
		sourceState, err := id.ComputeSourceState(nil)
		if err != nil {
			fmt.Fprintln(stderr, "Failed computing source state:", err)
			return 1
		}
		absDir, _ := filepath.Abs(workingDir)
		wtID := strings.TrimPrefix(model.SHA256String(absDir), model.SHA256Prefix)[:16]
		baseCommit := strings.Repeat("0", 40)
		if sourceState.HeadCommitSHA != nil {
			baseCommit = *sourceState.HeadCommitSHA
		}
		sess := model.AgentSession{
			SchemaVersion: model.SchemaVersionV1,
			RepositoryID:  repoID,
			Namespace:     "default",
			SessionID:     "sess-" + model.NewUUIDv4(),
			WorktreeID:    wtID,
			BaseCommitSHA: baseCommit,
			SourceState:   sourceState,
			CreatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		}
		if err := sessionStore.SaveSession(sess); err != nil {
			fmt.Fprintln(stderr, "Failed saving session:", err)
			return 1
		}
		tree := ""
		if sourceState.GitTreeSHA != nil {
			tree = *sourceState.GitTreeSHA
		}
		fmt.Fprintf(stdout, "Started session %s (tree=%s)\n", sess.SessionID, tree)
		return 0

	case "status":
		latest, err := sessionStore.LatestSession(repoID)
		if err != nil || latest == nil {
			fmt.Fprintln(stdout, "No active session found.")
			return 0
		}
		invs, _ := journalStore.ListInvocations(latest.SessionID)
		fmt.Fprintf(stdout, "Session: %s (active=%v, invocations=%d)\n", latest.SessionID, latest.FinishedAt == nil, len(invs))
		for _, rec := range invs {
			fmt.Fprintf(stdout, "  #%d %s outcome=%s eligible=%v tasks=%d\n",
				rec.Invocation.Sequence, rec.Invocation.InvocationID, rec.Invocation.Outcome, rec.EligibleForCheckpoint, len(rec.Tasks))
		}
		return 0

	case "end":
		var sessionID string
		if len(args) > 1 {
			sessionID = args[1]
		} else if latest, _ := sessionStore.LatestSession(repoID); latest != nil {
			sessionID = latest.SessionID
		}
		if sessionID == "" {
			fmt.Fprintln(stdout, "No session to end.")
			return 1
		}
		sess, err := sessionStore.LoadSession(sessionID)
		if err != nil || sess == nil {
			fmt.Fprintf(stderr, "Session not found: %s\n", sessionID)
			return 1
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		sess.FinishedAt = &now
		if err := sessionStore.SaveSession(*sess); err != nil {
			fmt.Fprintln(stderr, "Failed ending session:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Ended session %s\n", sessionID)
		return 0

	default:
		fmt.Fprintf(stdout, "Unknown session subcommand: %s\n", sub)
		return 1
	}
}

func handleRun(args []string, workingDir string, sessionStore *store.FileSessionStore, journalStore *store.FileInvocationJournalStore, stderr io.Writer) int {
	sepIdx := -1
	for i, a := range args {
		if a == "--" {
			sepIdx = i
			break
		}
	}
	var optTokens, cmdTokens []string
	if sepIdx >= 0 {
		optTokens = args[:sepIdx]
		cmdTokens = args[sepIdx+1:]
	} else {
		cmdTokens = args
	}
	if len(cmdTokens) == 0 {
		fmt.Fprintln(stderr, "Usage: agent-build-reuse run [--session <id>] -- <command...>")
		return 1
	}
	sessionID := resolveSessionID(cli.FlagValue(optTokens, "--session"), cli.RepoIDFromDir(workingDir), "", sessionStore)
	r := runner.NewInvocationRunner(workingDir, journalStore)
	res, err := r.Run(sessionID, cmdTokens, nil, true, true)
	if err != nil {
		fmt.Fprintln(stderr, "Invocation error:", err)
		return 1
	}
	return res.ExitCode
}
