package analysis

import "time"

// Config contains all trading strategy thresholds and parameters.
// These mirror the Python backtesting configuration for consistency.
type Config struct {
	// Account settings
	PositionNotionalUSD float64 // fixed spend per position (premium paid)
	Slippage            float64 // applies on both open and close

	// Data hygiene
	IgnoreIfPriceZeroOrNaN bool
	IgnoreIfVWSharpeNaN    bool

	// Open Rule: Cross
	EnableRuleCross bool
	OpenDiffCross   float64 // crossing threshold
	OpenPriceMin1   float64
	OpenPriceMax1   float64

	// Open Rule: Extreme
	EnableRuleExtreme bool
	OpenDiffExtreme   float64
	OpenDiffBase      float64 // vw_sharpe threshold on the side we're opening
	OpenPriceMin2     float64
	OpenPriceMax2     float64

	// Open Rule: Cheap
	EnableRuleCheap         bool
	OpenVWSharpeThreshCheap float64
	OpenPriceMin3           float64
	OpenPriceMax3           float64

	// Open Rule: VWSharpe Jump
	EnableRuleVWSharpeJump  bool
	OpenVWSharpeJumpDiffMin float64
	OpenVWSharpeJumpMin     float64 // vw_sharpe_side_current - vw_sharpe_side_prev > this
	OpenPriceMin4           float64
	OpenPriceMax4           float64

	// Time constraints
	OpenSecondsBeforeExpiry time.Duration // don't open if less than this to expiry

	// Close Rule: Diff Flip
	EnableRuleCloseDiffFlip bool
	CloseDiffFlip           float64 // if diff crosses against your side

	// Close Rule: Side VWSharpe Drop
	CloseSideVWSharpeDropFrac float64 // fraction drop vs open vw_sharpe on holding side

	// Close Rule: Near Expiry
	CloseSecondsBeforeExpiry time.Duration

	// Close Rule: Max Loss
	CloseMaxLossThreshold float64 // if pnl percentage < -this, don't close (e.g., 0.7 for 70%)
}

// DefaultConfig returns the default trading strategy configuration
// matching the Python backtesting parameters.
func DefaultConfig() Config {
	return Config{
		// Account settings
		PositionNotionalUSD: 10.0,
		Slippage:            0.0,

		// Data hygiene
		IgnoreIfPriceZeroOrNaN: true,
		IgnoreIfVWSharpeNaN:    true,

		// Open Rule: Cross
		EnableRuleCross: true,
		OpenDiffCross:   0.9,
		OpenPriceMin1:   0.5,
		OpenPriceMax1:   0.9,

		// Open Rule: Extreme
		EnableRuleExtreme: true,
		OpenDiffExtreme:   0.9,
		OpenDiffBase:      0.9,
		OpenPriceMin2:     0.01,
		OpenPriceMax2:     0.9,

		// Open Rule: Cheap
		EnableRuleCheap:         true,
		OpenVWSharpeThreshCheap: 1.5,
		OpenPriceMin3:           0.01,
		OpenPriceMax3:           0.05,

		// Open Rule: VWSharpe Jump
		EnableRuleVWSharpeJump:  true,
		OpenVWSharpeJumpDiffMin: 0.5,
		OpenVWSharpeJumpMin:     0.2,
		OpenPriceMin4:           0.1,
		OpenPriceMax4:           0.52,

		// Time constraints
		OpenSecondsBeforeExpiry: 180 * time.Second,

		// Close Rule: Diff Flip
		EnableRuleCloseDiffFlip: false,
		CloseDiffFlip:           0.05,

		// Close Rule: Side VWSharpe Drop
		CloseSideVWSharpeDropFrac: 0.2, // 20% drop

		// Close Rule: Near Expiry
		CloseSecondsBeforeExpiry: 180 * time.Second,

		// Close Rule: Max Loss
		CloseMaxLossThreshold: 0.7, // 70% loss
	}
}
