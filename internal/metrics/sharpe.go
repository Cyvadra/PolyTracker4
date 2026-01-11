package metrics

import "math"

// SharpeFromCurve computes a simple Sharpe ratio from a PnL curve.
//
// The curve is expected to be cumulative PnL values sampled over time.
// We compute per-step returns as differences between consecutive P values.
//
// maxSteps controls how many "return steps" are used (e.g. 10,000).
// If maxSteps <= 0, all available steps are used.
func SharpeFromCurve(points []float64, maxSteps int) (float64, bool) {
	if len(points) < 2 {
		return 0, false
	}

	// Trim to last (maxSteps+1) points so we have maxSteps returns.
	if maxSteps > 0 {
		want := maxSteps + 1
		if len(points) > want {
			points = points[len(points)-want:]
		}
	}
	if len(points) < 2 {
		return 0, false
	}

	rets := make([]float64, 0, len(points)-1)
	changes := 0
	for i := 1; i < len(points); i++ {
		d := points[i] - points[i-1]
		rets = append(rets, d)
		if d != 0 {
			changes++
		}
	}
	if len(rets) == 0 {
		return 0, false
	}
	// If the curve is almost constant, treat as invalid.
	if changes < int(math.Max(8, float64(len(rets))/200)) {
		return 0, false
	}

	mean := 0.0
	for _, r := range rets {
		mean += r
	}
	mean /= float64(len(rets))

	variance := 0.0
	for _, r := range rets {
		diff := r - mean
		variance += diff * diff
	}
	variance /= float64(len(rets))
	std := math.Sqrt(variance)
	if std == 0 {
		return 0, true
	}

	// Scale by sqrt(N) so Sharpe is comparable across different step counts.
	return (mean / std) * math.Sqrt(float64(len(rets))), true
}

