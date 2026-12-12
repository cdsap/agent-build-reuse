package checkpoint

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

type CandidateSelectionResult struct {
	Eligible            bool
	SelectedInvocations []model.InvocationRecord
	RejectionReason     string
	Detail              string
}

// SelectCandidate mirrors Kotlin CheckpointSelector (exact tree match, multi-invocation coverage,
// conservative failure invalidation).
func SelectCandidate(invocations []model.InvocationRecord, target model.SourceState, requiredTasks []string) CandidateSelectionResult {
	if target.GitTreeSHA == nil || *target.GitTreeSHA == "" {
		return CandidateSelectionResult{Eligible: false, RejectionReason: "MISSING_TARGET_TREE", Detail: "Target source state has no gitTreeSha"}
	}
	targetTree := *target.GitTreeSHA

	sorted := append([]model.InvocationRecord(nil), invocations...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Invocation.Sequence < sorted[j].Invocation.Sequence })

	var matching []model.InvocationRecord
	for _, rec := range sorted {
		if matchesSourceState(rec.Invocation.SourceBefore, target) &&
			rec.Invocation.SourceAfter != nil &&
			matchesSourceState(*rec.Invocation.SourceAfter, target) {
			matching = append(matching, rec)
		}
	}
	if len(matching) == 0 {
		return CandidateSelectionResult{
			Eligible:        false,
			RejectionReason: "NO_MATCHING_INVOCATION",
			Detail:          "No invocation matched target tree " + targetTree,
		}
	}

	// Conservative failure invalidation: track latest valid invocations since last failure on target tree
	var selected []model.InvocationRecord
	covered := map[string]bool{}
	for _, rec := range matching {
		if !rec.Completed || !rec.EligibleForCheckpoint || rec.Invocation.Outcome != "SUCCEEDED" {
			selected = nil
			covered = map[string]bool{}
			continue
		}
		selected = append(selected, rec)
		for _, t := range rec.Invocation.RequestedTasks {
			covered[t] = true
		}
		for _, t := range rec.Tasks {
			if t.Outcome != "FAILED" {
				covered[t.TaskPath] = true
			}
		}
	}

	if len(selected) == 0 {
		return CandidateSelectionResult{
			Eligible:        false,
			RejectionReason: "INVALIDATED_BY_FAILURE",
			Detail:          "Most recent invocation on target tree failed or was incomplete",
		}
	}

	var missing []string
	for _, req := range requiredTasks {
		if !isTaskCovered(req, covered) {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return CandidateSelectionResult{
			Eligible:        false,
			RejectionReason: "MISSING_REQUIRED_TASKS",
			Detail:          "Missing task coverage: " + strings.Join(missing, ", "),
		}
	}

	return CandidateSelectionResult{
		Eligible:            true,
		SelectedInvocations: selected,
		Detail:              fmt.Sprintf("Selected %d invocation(s) matching tree %s", len(selected), targetTree),
	}
}

func matchesSourceState(actual, target model.SourceState) bool {
	if actual.GitTreeSHA == nil || target.GitTreeSHA == nil {
		return false
	}
	return *actual.GitTreeSHA == *target.GitTreeSHA && actual.ExternalInputsDigest == target.ExternalInputsDigest
}

func isTaskCovered(required string, covered map[string]bool) bool {
	if covered[required] {
		return true
	}
	norm := required
	if !strings.HasPrefix(norm, ":") {
		norm = ":" + norm
	}
	if covered[norm] {
		return true
	}
	suffix := ":" + strings.TrimPrefix(required, ":")
	for k := range covered {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}
