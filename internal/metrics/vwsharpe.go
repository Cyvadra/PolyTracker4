package metrics

import "math"

type HolderShares struct {
	ProxyWallet string
	Shares      float64
}

// ValueWeightedSharpe computes a value-weighted sharpe:
//
//	sum_i (value_i * sharpe_i) / sum_i (value_i)
//
// where value_i = shares_i * price.
func ValueWeightedSharpe(holders []HolderShares, price float64, sharpeByWallet map[string]float64) (float64, bool) {
	if price <= 0 {
		return math.NaN(), false
	}
	num := 0.0
	den := 0.0
	for _, h := range holders {
		if h.ProxyWallet == "" || h.Shares <= 0 {
			continue
		}
		value := h.Shares * price
		if value <= 0 {
			continue
		}
		sh, ok := sharpeByWallet[h.ProxyWallet]
		if !ok {
			// Neutral default to avoid overfitting missing data.
			sh = 0.4
		}
		num += value * sh
		den += value
	}
	if den <= 0 {
		return math.NaN(), false
	}
	return num / den, true
}
