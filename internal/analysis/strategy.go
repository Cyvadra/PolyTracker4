package analysis

// ShouldOpenPosition combines opening conditions (OR).
// Returns (side, reason, shouldOpen).
// Each rule can be enabled/disabled via Config switches.
func ShouldOpenPosition(prev, curr Snapshot, cfg Config) (Side, string, bool) {
	// Ensure quotes are valid for both sides
	if !IsValidQuote(curr.PriceUp, curr.VWSharpeUp, cfg) ||
		!IsValidQuote(curr.PriceDown, curr.VWSharpeDown, cfg) {
		return "", "skip_open: invalid quote(s) (price==0/NaN or vw_sharpe NaN)", false
	}

	// Don't open if too close to expiry
	if reason, skip := CheckOpenNearExpiry(curr, cfg); skip {
		return "", reason, false
	}

	// Check each rule if enabled
	if cfg.EnableRuleCross {
		if side, reason, ok := OpenRuleCross(prev, curr, cfg); ok {
			return side, reason, true
		}
	}

	if cfg.EnableRuleExtreme {
		if side, reason, ok := OpenRuleExtreme(curr, cfg); ok {
			return side, reason, true
		}
	}

	if cfg.EnableRuleCheap {
		if side, reason, ok := OpenRuleCheap(curr, cfg); ok {
			return side, reason, true
		}
	}

	if cfg.EnableRuleVWSharpeJump {
		if side, reason, ok := OpenRuleVWSharpeJump(prev, curr, cfg); ok {
			return side, reason, true
		}
	}

	return "", "", false
}

// ShouldClosePosition combines closing conditions (OR).
// Returns (reason, shouldClose).
func ShouldClosePosition(pos Position, curr Snapshot, cfg Config) (string, bool) {
	// Check slug change first (market rotation)
	if reason, shouldClose := CloseRuleSlugChanged(pos, curr); shouldClose {
		return reason, true
	}

	// Max loss check: if already losing greatly, don't close (wait for recovery)
	markPrice := GetMarkPrice(curr, pos.Side)
	if pos.OpenFillPrice > 0 {
		pnlFrac := (markPrice - pos.OpenFillPrice) / pos.OpenFillPrice
		if pnlFrac < -cfg.CloseMaxLossThreshold {
			return "skip_close: already losing greatly", false
		}
	}

	// Diff flip rule
	if cfg.EnableRuleCloseDiffFlip {
		if reason, shouldClose := CloseRuleDiffFlip(pos, curr, cfg); shouldClose {
			return reason, true
		}
	}

	// Side VWSharpe drop rule
	if reason, shouldClose := CloseRuleSideVWSharpeDrop(pos, curr, cfg); shouldClose {
		return reason, true
	}

	// Near expiry rule
	if reason, shouldClose := CloseRuleNearExpiry(pos, curr, cfg); shouldClose {
		return reason, true
	}

	return "", false
}

// EvaluateSignal returns a trading signal based on current market state
func EvaluateSignal(prev, curr Snapshot, pos *Position, cfg Config) Signal {
	// If we have a position, check for close first
	if pos != nil {
		if reason, shouldClose := ShouldClosePosition(*pos, curr, cfg); shouldClose {
			return Signal{
				Action:   SignalClose,
				Side:     pos.Side,
				Reason:   reason,
				Snapshot: curr,
			}
		}
		// Already have a position, don't open another
		return Signal{Action: SignalNone, Snapshot: curr}
	}

	// No position, check for open
	if side, reason, shouldOpen := ShouldOpenPosition(prev, curr, cfg); shouldOpen {
		return Signal{
			Action:   SignalOpen,
			Side:     side,
			Reason:   reason,
			Snapshot: curr,
		}
	}

	return Signal{Action: SignalNone, Snapshot: curr}
}
