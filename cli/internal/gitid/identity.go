package gitid

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

type WorkingTreeIdentity struct {
	WorkDir            string
	UntrackedPolicy    string
	UntrackedAllowlist []string
}

func NewWorkingTreeIdentity(workDir string) *WorkingTreeIdentity {
	return &WorkingTreeIdentity{
		WorkDir:         workDir,
		UntrackedPolicy: "EXCLUDE",
	}
}

func (w *WorkingTreeIdentity) ComputeSourceState(externalInputs map[string]string) (model.SourceState, error) {
	headCommit, err := w.runGit(nil, "rev-parse", "HEAD")
	if err != nil {
		return model.SourceState{}, err
	}
	headCommit = strings.TrimSpace(headCommit)

	stagedChanges, _ := w.runGit(nil, "diff", "--cached", "--name-only")
	unstagedChanges, _ := w.runGit(nil, "diff", "--name-only")
	untrackedFiles, _ := w.runGit(nil, "ls-files", "--others", "--exclude-standard")

	workingTreeSHA, err := w.computeWorkingTreeSHA()
	if err != nil {
		return model.SourceState{}, err
	}

	keys := make([]string, 0, len(externalInputs))
	for k := range externalInputs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, fmt.Sprintf("%s=%s", k, externalInputs[k]))
	}
	extDigest := model.SHA256Parts(pairs)

	policy := w.UntrackedPolicy
	if policy == "" {
		policy = "EXCLUDE"
	}

	return model.SourceState{
		SchemaVersion:        model.SchemaVersionV1,
		GitTreeSHA:           model.StrPtr(workingTreeSHA),
		HeadCommitSHA:        model.StrPtr(headCommit),
		ExternalInputsDigest: extDigest,
		ExternalInputKeys:    keys,
		UntrackedPolicy:      policy,
		HasStagedChanges:     strings.TrimSpace(stagedChanges) != "",
		HasUnstagedChanges:   strings.TrimSpace(unstagedChanges) != "",
		HasUntrackedFiles:    strings.TrimSpace(untrackedFiles) != "",
	}, nil
}

func (w *WorkingTreeIdentity) ComputeStagedTreeSHA() (string, error) {
	out, err := w.runGit(nil, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (w *WorkingTreeIdentity) ComputeCommitTreeSHA(ref string) (string, error) {
	if ref == "" {
		ref = "HEAD"
	}
	out, err := w.runGit(nil, "rev-parse", ref+"^{tree}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (w *WorkingTreeIdentity) RevParse(ref string) (string, error) {
	out, err := w.runGit(nil, "rev-parse", ref)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (w *WorkingTreeIdentity) computeWorkingTreeSHA() (string, error) {
	tmpFile, err := os.CreateTemp("", "abr-git-index-*.idx")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	// Seed temp index via `read-tree $(write-tree)` so every entry has zeroed stat cache,
	// making `git add -u` 100% immune to same-second, same-size racy-git mutations.
	stagedTree, err := w.ComputeStagedTreeSHA()
	if err != nil {
		return "", err
	}
	_ = os.Remove(tmpPath)

	env := []string{"GIT_INDEX_FILE=" + tmpPath}
	if _, err := w.runGit(env, "read-tree", stagedTree); err != nil {
		return "", err
	}

	switch w.UntrackedPolicy {
	case "INCLUDE_ALL":
		if _, err := w.runGit(env, "add", "-A"); err != nil {
			return "", err
		}
	case "ALLOWLISTED":
		if _, err := w.runGit(env, "add", "-u"); err != nil {
			return "", err
		}
		sorted := append([]string(nil), w.UntrackedAllowlist...)
		sort.Strings(sorted)
		for _, rel := range sorted {
			if _, err := os.Stat(filepath.Join(w.WorkDir, rel)); err == nil {
				if _, err := w.runGit(env, "add", "--", rel); err != nil {
					return "", err
				}
			}
		}
	default: // EXCLUDE
		if _, err := w.runGit(env, "add", "-u"); err != nil {
			return "", err
		}
	}

	out, err := w.runGit(env, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (w *WorkingTreeIdentity) runGit(extraEnv []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = w.WorkDir
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s failed: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return out.String(), nil
}
