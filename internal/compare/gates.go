package compare

import (
	"fmt"
	"slices"
)

// EvaluateGates evaluates the configured comparison gates.
func EvaluateGates(result Result, options Options) GateResult {
	failures := make([]string, 0, 2)
	regressions := len(result.Cases.Regressed)
	if options.FailOnRegression && regressions > 0 {
		failures = append(failures, fmt.Sprintf("%d case(s) regressed", regressions))
	}
	if options.MaxRegressions != nil && regressions > *options.MaxRegressions {
		failures = append(failures, fmt.Sprintf("%d regressions exceeds maximum %d", regressions, *options.MaxRegressions))
	}
	if options.MaxTokenIncreasePercent != nil {
		oldTokens := result.Run.Old.TotalTokens
		newTokens := result.Run.New.TotalTokens
		switch {
		case slices.Contains(result.Run.Old.Missing, "total_tokens") || slices.Contains(result.Run.New.Missing, "total_tokens"):
			failures = append(failures, "token increase cannot be evaluated: total tokens is unknown")
		case oldTokens == 0 && newTokens > 0:
			failures = append(failures, "token increase exceeds limit: old total tokens is 0")
		case oldTokens > 0:
			// Multiply before dividing. Dividing first rounds 7/100 up, so
			// an increase equal to the limit read as just above it.
			increasePercent := float64(newTokens-oldTokens) * 100 / float64(oldTokens)
			if increasePercent > *options.MaxTokenIncreasePercent {
				failures = append(failures, tokenIncreaseFailure(increasePercent, *options.MaxTokenIncreasePercent))
			}
		}
	}
	return GateResult{Passed: len(failures) == 0, Failures: failures}
}

func tokenIncreaseFailure(increase, limit float64) string {
	actual, allowed := fmt.Sprintf("%.2f", increase), fmt.Sprintf("%.2f", limit)
	if actual == allowed {
		return fmt.Sprintf("token increase %g%% exceeds limit %g%%", increase, limit)
	}
	return fmt.Sprintf("token increase %s%% exceeds limit %s%%", actual, allowed)
}
