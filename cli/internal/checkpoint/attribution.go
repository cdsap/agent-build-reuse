package checkpoint

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// KeyAttributionDecision describes whether version-gated build-op key attribution
// completely covered all required tasks or must fall back to clean validation.
type KeyAttributionDecision struct {
	CompleteCoverage bool
	SelectedKeys     []string
	Unattributed     []string
	Reason           string
}

// SelectAttributedKeysOrFallback implements VersionGatedKeyAttributionSelector (ABR-11 / ABR-17).
func SelectAttributedKeysOrFallback(gradleVersion string, requiredTasks []string, observations []model.TaskKeyObservation, incompleteTelemetry bool) KeyAttributionDecision {
	if gradleVersion != "9.7.1" {
		return KeyAttributionDecision{Unattributed: requiredTasks, Reason: "UNSUPPORTED_GRADLE_VERSION:" + gradleVersion}
	}
	if incompleteTelemetry {
		return KeyAttributionDecision{Unattributed: requiredTasks, Reason: "INCOMPLETE_TELEMETRY_INCLUDED_BUILD_OR_TRANSFORM"}
	}
	sorted := append([]model.TaskKeyObservation(nil), observations...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].InvocationSequence < sorted[j].InvocationSequence })
	latest := map[string]model.TaskKeyObservation{}
	for _, o := range sorted {
		latest[o.TaskPath] = o
	}
	var missing []string
	for _, req := range requiredTasks {
		if _, ok := latest[req]; !ok {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return KeyAttributionDecision{Unattributed: missing, Reason: "UNATTRIBUTED_REQUIRED_TASKS:" + strings.Join(missing, ",")}
	}
	keySet := map[string]bool{}
	for _, req := range requiredTasks {
		obs := latest[req]
		if obs.Origin == "LOCAL_AGENT" || obs.Origin == "STAGING_LOCAL" {
			keySet[obs.NativeKey] = true
		}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return KeyAttributionDecision{
		CompleteCoverage: true,
		SelectedKeys:     keys,
		Reason:           fmt.Sprintf("ATTRIBUTED_%d_TASKS_%d_LOCAL_KEYS", len(requiredTasks), len(keys)),
	}
}
