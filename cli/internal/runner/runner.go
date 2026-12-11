package runner

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

var (
	sensitiveKeywords = []string{
		"password", "passwd", "pwd", "token", "secret", "apikey", "api_key",
		"api-key", "auth", "authorization", "credential", "bearer", "signing", "privatekey",
	}
	urlCredsRe = regexp.MustCompile(`(https?://)([^/@\s:]+):([^/@\s]+)@`)
)

func RedactArguments(args []string) []string {
	out := make([]string, 0, len(args))
	redactNext := false
	for _, arg := range args {
		if redactNext {
			out = append(out, "<REDACTED>")
			redactNext = false
			continue
		}
		if eqIdx := strings.IndexByte(arg, '='); eqIdx > 0 {
			k := arg[:eqIdx]
			v := arg[eqIdx+1:]
			if isSensitiveKey(k) {
				out = append(out, k+"=<REDACTED>")
			} else {
				out = append(out, k+"="+urlCredsRe.ReplaceAllString(v, "${1}<REDACTED>:<REDACTED>@"))
			}
		} else if strings.HasPrefix(arg, "-") && isSensitiveKey(arg) {
			out = append(out, arg)
			redactNext = true
		} else {
			out = append(out, urlCredsRe.ReplaceAllString(arg, "${1}<REDACTED>:<REDACTED>@"))
		}
	}
	return out
}

func isSensitiveKey(k string) bool {
	lower := strings.ToLower(k)
	for _, kw := range sensitiveKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func ExtractRequestedTasks(command []string) []string {
	if len(command) <= 1 {
		return []string{}
	}
	skipFlags := map[string]bool{
		"-p": true, "--project-dir": true, "-b": true, "--build-file": true,
		"-c": true, "--settings-file": true, "--tests": true, "-x": true,
		"--exclude-task": true, "-I": true, "--init-script": true,
	}
	tasks := []string{}
	skipNext := false
	for _, tok := range command[1:] {
		if skipNext {
			skipNext = false
			continue
		}
		if skipFlags[tok] {
			skipNext = true
			continue
		}
		if strings.HasPrefix(tok, "-") {
			continue
		}
		tasks = append(tasks, tok)
	}
	return tasks
}

type RunResult struct {
	Record   model.InvocationRecord
	ExitCode int
}

type InvocationRunner struct {
	WorkingDir   string
	JournalStore *store.FileInvocationJournalStore
	Identity     *gitid.WorkingTreeIdentity
}

func NewInvocationRunner(workingDir string, journalStore *store.FileInvocationJournalStore) *InvocationRunner {
	return &InvocationRunner{
		WorkingDir:   workingDir,
		JournalStore: journalStore,
		Identity:     gitid.NewWorkingTreeIdentity(workingDir),
	}
}

func (r *InvocationRunner) Run(sessionID string, command []string, externalInputs map[string]string, injectGradleProps bool, inheritIO bool) (RunResult, error) {
	if len(command) == 0 {
		return RunResult{}, errors.New("command must not be empty")
	}
	invocationID := "inv-" + model.NewUUIDv4()
	seq, err := r.JournalStore.NextSequence(sessionID)
	if err != nil {
		return RunResult{}, err
	}
	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	sourceBefore, err := r.Identity.ComputeSourceState(externalInputs)
	if err != nil {
		return RunResult{}, err
	}
	requestedTasks := ExtractRequestedTasks(command)
	redactedArgs := RedactArguments(command)
	toolchain := model.ToolchainInfo{
		GradleVersion:  "detected-at-runtime",
		JavaVersion:    "external",
		JavaVendor:     "external",
		OSName:         runtime.GOOS,
		OSArch:         runtime.GOARCH,
		PluginVersions: map[string]string{},
	}

	initialInv := model.BuildInvocation{
		SchemaVersion:     model.SchemaVersionV1,
		InvocationID:      invocationID,
		SessionID:         sessionID,
		Sequence:          seq,
		SourceBefore:      sourceBefore,
		RequestedTasks:    requestedTasks,
		RedactedArguments: redactedArgs,
		Toolchain:         toolchain,
		Outcome:           "INCOMPLETE",
		StartedAt:         startedAt,
	}

	if err := r.JournalStore.SaveInvocation(model.InvocationRecord{
		SchemaVersion:         model.SchemaVersionV1,
		Invocation:            initialInv,
		Completed:             false,
		EligibleForCheckpoint: false,
		IneligibilityReason:   model.StrPtr("INCOMPLETE_BUILD"),
		Tasks:                 []model.TaskExecution{},
	}); err != nil {
		return RunResult{}, err
	}

	_ = r.JournalStore.WriteActiveInvocation(model.ActiveInvocationPointer{
		SchemaVersion: model.SchemaVersionV1,
		SessionID:     sessionID,
		InvocationID:  invocationID,
		CreatedAt:     startedAt,
	})

	effectiveCmd := command
	if injectGradleProps && isGradleCommand(command[0]) {
		effectiveCmd = augmentGradleCommand(command, r.JournalStore.JournalRoot, sessionID)
	}

	cmd := exec.Command(effectiveCmd[0], effectiveCmd[1:]...)
	cmd.Dir = r.WorkingDir
	if inheritIO {
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	runErr := cmd.Run()
	_ = r.JournalStore.ClearActiveInvocation(sessionID)

	exitCode := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
		}
	}

	finishedAt := time.Now().UTC().Format(time.RFC3339Nano)
	sourceAfter, err := r.Identity.ComputeSourceState(externalInputs)
	if err != nil {
		return RunResult{}, err
	}
	taskRec, _ := r.JournalStore.ReadTaskJournal(sessionID, invocationID)

	outcome := "FAILED"
	if exitCode == 0 && (taskRec == nil || !taskRec.AnyTaskFailed) {
		outcome = "SUCCEEDED"
	}

	sourceChanged := ptrVal(sourceBefore.GitTreeSHA) != ptrVal(sourceAfter.GitTreeSHA) ||
		sourceBefore.ExternalInputsDigest != sourceAfter.ExternalInputsDigest

	eligible := true
	var reason *string
	switch {
	case outcome != "SUCCEEDED":
		eligible = false
		reason = model.StrPtr("INVOCATION_FAILED")
	case sourceChanged:
		eligible = false
		reason = model.StrPtr("SOURCE_CHANGED_DURING_BUILD")
	case taskRec != nil && !taskRec.BuildFinishedClean:
		eligible = false
		reason = model.StrPtr("TASK_JOURNAL_INCOMPLETE")
	}

	finalInv := initialInv
	finalInv.SourceAfter = &sourceAfter
	finalInv.Outcome = outcome
	finalInv.FinishedAt = &finishedAt

	tasks := []model.TaskExecution{}
	if taskRec != nil && taskRec.Tasks != nil {
		tasks = taskRec.Tasks
	}

	finalRec := model.InvocationRecord{
		SchemaVersion:         model.SchemaVersionV1,
		Invocation:            finalInv,
		Completed:             true,
		EligibleForCheckpoint: eligible,
		IneligibilityReason:   reason,
		ExitCode:              model.IntPtr(exitCode),
		Tasks:                 tasks,
	}
	if err := r.JournalStore.SaveInvocation(finalRec); err != nil {
		return RunResult{}, err
	}
	return RunResult{Record: finalRec, ExitCode: exitCode}, nil
}

func isGradleCommand(exe string) bool {
	base := strings.ToLower(filepath.Base(exe))
	return base == "gradlew" || base == "gradlew.bat" || base == "gradle"
}

func augmentGradleCommand(cmd []string, journalRoot, sessionID string) []string {
	absJournal, err := filepath.Abs(journalRoot)
	if err != nil {
		absJournal = journalRoot
	}
	out := append([]string(nil), cmd...)
	hasJournal := false
	hasSession := false
	for _, a := range out {
		if strings.HasPrefix(a, "-PagentBuildReuse.journalDir=") {
			hasJournal = true
		}
		if strings.HasPrefix(a, "-PagentBuildReuse.sessionId=") {
			hasSession = true
		}
	}
	if !hasJournal {
		out = append(out, "-PagentBuildReuse.journalDir="+absJournal)
	}
	if !hasSession {
		out = append(out, "-PagentBuildReuse.sessionId="+sessionID)
	}
	return out
}

func ptrVal(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
