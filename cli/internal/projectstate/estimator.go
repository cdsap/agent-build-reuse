package projectstate

import "fmt"

// SelectiveRestoreEstimator mirrors Kotlin ABR-11 / ABR-16 critical-path cost/benefit gate.

const (
	RecommendRestoreFullProfile = "RESTORE_FULL_PROFILE"
	RecommendSkipRestore        = "SKIP_RESTORE_USE_NORMAL_BUILD"
)

type CostBenefitEstimate struct {
	Recommendation          string
	EstimatedTransferMs     int64
	EstimatedTotalRestoreMs int64
	CriticalPathSavingsMs   int64
	NetGainMs               int64
	Reason                  string
}

func EvaluateSelectiveRestore(
	transferBytes int64,
	effectiveThroughputBytesPerSec int64,
	verifyAndUnpackMs int64,
	measuredCriticalPathAvoidedMs int64,
	dependencyClosureCoherent bool,
	minNetGainMs int64,
) CostBenefitEstimate {
	if !dependencyClosureCoherent {
		return CostBenefitEstimate{
			Recommendation:        RecommendSkipRestore,
			CriticalPathSavingsMs: measuredCriticalPathAvoidedMs,
			NetGainMs:             -verifyAndUnpackMs,
			Reason:                "INCOHERENT_DEPENDENCY_CLOSURE",
		}
	}
	if effectiveThroughputBytesPerSec < 1 {
		effectiveThroughputBytesPerSec = 1
	}
	transferMs := (transferBytes * 1000) / effectiveThroughputBytesPerSec
	totalRestoreMs := transferMs + verifyAndUnpackMs
	netGain := measuredCriticalPathAvoidedMs - totalRestoreMs
	if netGain >= minNetGainMs {
		return CostBenefitEstimate{
			Recommendation:          RecommendRestoreFullProfile,
			EstimatedTransferMs:     transferMs,
			EstimatedTotalRestoreMs: totalRestoreMs,
			CriticalPathSavingsMs:   measuredCriticalPathAvoidedMs,
			NetGainMs:               netGain,
			Reason:                  fmt.Sprintf("NET_CRITICAL_PATH_GAIN_%dMS", netGain),
		}
	}
	return CostBenefitEstimate{
		Recommendation:          RecommendSkipRestore,
		EstimatedTransferMs:     transferMs,
		EstimatedTotalRestoreMs: totalRestoreMs,
		CriticalPathSavingsMs:   measuredCriticalPathAvoidedMs,
		NetGainMs:               netGain,
		Reason:                  "RESTORE_OVERHEAD_EXCEEDS_THRESHOLD",
	}
}
