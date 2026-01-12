package metrics

import "math"

// Sharpe bounds for extreme value handling.
const (
	SharpeMin     = -5.0
	SharpeMax     = 10.0
	SharpeMedian  = 0.38
	amountMinimum = 200
)

// SharpeFromCurve computes a simple Sharpe ratio from a PnL curve.
//
// The curve is expected to be cumulative PnL values sampled over time.
// We compute per-step returns as differences between consecutive P values.
//
// maxSteps controls how many "return steps" are used (e.g. 10,000).
// If maxSteps <= 0, all available steps are used.
//
// Extreme case handling:
//   - If sum of absolute changes < 200, returns median Sharpe.
//   - If std == 0 (user never loses), returns SharpeMax (10.0).
//   - Final Sharpe is clamped to [SharpeMin, SharpeMax] = [-5, 10].
func SharpeFromCurve(points []float64, maxSteps int) (float64, bool) {
	if len(points) < 2 {
		return SharpeMedian, false
	}

	// Trim to last (maxSteps+1) points so we have maxSteps returns.
	if maxSteps > 0 {
		want := maxSteps + 1
		if len(points) > want {
			points = points[len(points)-want:]
		}
	}
	if len(points) < 2 {
		return SharpeMedian, false
	}

	rets := make([]float64, 0, len(points)-1)
	changes := 0
	absChangeSum := 0.0
	for i := 1; i < len(points); i++ {
		d := points[i] - points[i-1]
		rets = append(rets, d)
		absChangeSum += math.Abs(d)
		if d != 0 {
			changes++
		}
	}
	if len(rets) == 0 {
		return SharpeMedian, false
	}

	// If the curve is almost constant, treat as invalid.
	if changes < int(math.Max(8, float64(len(rets))/200)) {
		return SharpeMedian, false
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

	// If std == 0, user never loses (no variance). Return max Sharpe.
	if std == 0 {
		return SharpeMax, true
	}

	// Scale by sqrt(N) so Sharpe is comparable across different step counts.
	sharpe := (mean / std) * math.Sqrt(float64(len(rets)))

	// If sum of absolute changes < amountMinimum, insufficient activity
	if absChangeSum < amountMinimum {
		diff := sharpe - SharpeMedian
		ratio := absChangeSum / amountMinimum // 0 ~ 1
		sharpe = SharpeMedian + diff*ratio    // 差值按比例缩小
	}

	// Clamp to valid bounds.
	if sharpe < SharpeMin {
		sharpe = SharpeMin
	} else if sharpe > SharpeMax {
		sharpe = SharpeMax
	}

	return sharpe, true
}
