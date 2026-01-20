package analysis

import (
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Config contains all trading strategy thresholds and parameters.
// These mirror the Python backtesting configuration for consistency.
type Config struct {
	// Account settings
	PositionNotionalUSD float64 `yaml:"position_notional_usd"` // fixed spend per position (premium paid)
	Slippage            float64 `yaml:"slippage"`              // applies on both open and close

	// Data hygiene
	IgnoreIfPriceZeroOrNaN bool `yaml:"ignore_if_price_zero_or_nan"`
	IgnoreIfVWSharpeNaN    bool `yaml:"ignore_if_vwsharpe_nan"`

	// Open Rule: Cross
	EnableRuleCross bool    `yaml:"enable_rule_cross"`
	OpenDiffCross   float64 `yaml:"open_diff_cross"` // crossing threshold
	OpenPriceMin1   float64 `yaml:"open_price_min_1"`
	OpenPriceMax1   float64 `yaml:"open_price_max_1"`

	// Open Rule: Extreme
	EnableRuleExtreme bool    `yaml:"enable_rule_extreme"`
	OpenDiffExtreme   float64 `yaml:"open_diff_extreme"`
	OpenDiffBase      float64 `yaml:"open_diff_base"` // vw_sharpe threshold on the side we're opening
	OpenPriceMin2     float64 `yaml:"open_price_min_2"`
	OpenPriceMax2     float64 `yaml:"open_price_max_2"`

	// Open Rule: Cheap
	EnableRuleCheap         bool    `yaml:"enable_rule_cheap"`
	OpenVWSharpeThreshCheap float64 `yaml:"open_vwsharpe_thresh_cheap"`
	OpenPriceMin3           float64 `yaml:"open_price_min_3"`
	OpenPriceMax3           float64 `yaml:"open_price_max_3"`

	// Open Rule: VWSharpe Jump
	EnableRuleVWSharpeJump  bool    `yaml:"enable_rule_vwsharpe_jump"`
	OpenVWSharpeJumpDiffMin float64 `yaml:"open_vwsharpe_jump_diff_min"`
	OpenVWSharpeJumpMin     float64 `yaml:"open_vwsharpe_jump_min"` // vw_sharpe_side_current - vw_sharpe_side_prev > this
	OpenPriceMin4           float64 `yaml:"open_price_min_4"`
	OpenPriceMax4           float64 `yaml:"open_price_max_4"`

	// Time constraints
	OpenSecondsBeforeExpiry time.Duration `yaml:"open_seconds_before_expiry"` // don't open if less than this to expiry

	// Close Rule: Diff Flip
	EnableRuleCloseDiffFlip bool    `yaml:"enable_rule_close_diff_flip"`
	CloseDiffFlip           float64 `yaml:"close_diff_flip"` // if diff crosses against your side

	// Close Rule: Side VWSharpe Drop
	CloseSideVWSharpeDropFrac float64 `yaml:"close_side_vwsharpe_drop_frac"` // fraction drop vs open vw_sharpe on holding side

	// Close Rule: Near Expiry
	CloseSecondsBeforeExpiry time.Duration `yaml:"close_seconds_before_expiry"`

	// Close Rule: Max Loss
	CloseMaxLossThreshold float64 `yaml:"close_max_loss_threshold"` // if pnl percentage < -this, don't close (e.g., 0.7 for 70%)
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
		OpenDiffCross:   1.3,
		OpenPriceMin1:   0.3,
		OpenPriceMax1:   0.9,

		// Open Rule: Extreme
		EnableRuleExtreme: true,
		OpenDiffExtreme:   1.3,
		OpenDiffBase:      0.7,
		OpenPriceMin2:     0.01,
		OpenPriceMax2:     0.95,

		// Open Rule: Cheap
		EnableRuleCheap:         true,
		OpenVWSharpeThreshCheap: 1.5,
		OpenPriceMin3:           0.05,
		OpenPriceMax3:           0.2,

		// Open Rule: VWSharpe Jump
		EnableRuleVWSharpeJump:  true,
		OpenVWSharpeJumpDiffMin: 0.9,
		OpenVWSharpeJumpMin:     0.4,
		OpenPriceMin4:           0.2,
		OpenPriceMax4:           0.6,

		// Time constraints
		OpenSecondsBeforeExpiry: 240 * time.Second,

		// Close Rule: Diff Flip
		EnableRuleCloseDiffFlip: false,
		CloseDiffFlip:           0.05,

		// Close Rule: Side VWSharpe Drop
		CloseSideVWSharpeDropFrac: 0.1, // 10% drop

		// Close Rule: Near Expiry
		CloseSecondsBeforeExpiry: 100 * time.Second,

		// Close Rule: Max Loss
		CloseMaxLossThreshold: 0.7, // 70% loss
	}
}

// LoadConfig loads the configuration from a YAML file.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	err = yaml.Unmarshal(data, &cfg)
	return cfg, err
}
