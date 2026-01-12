package analysis

import (
	"fmt"
	"math"
	"time"
)

// CrossAbove checks if vwsharpe_diff crossed above a threshold
func CrossAbove(prev, curr Snapshot, threshold float64) bool {
	return (prev.VWSharpeDiff() <= threshold || prev.SlugName != curr.SlugName) &&
		curr.VWSharpeDiff() > threshold
}

// CrossBelow checks if vwsharpe_diff crossed below a threshold
func CrossBelow(prev, curr Snapshot, threshold float64) bool {
	return (prev.VWSharpeDiff() >= threshold || prev.SlugName != curr.SlugName) &&
		curr.VWSharpeDiff() < threshold
}

// OpenRuleCross implements the crossing rule for opening positions.
// - If vwsharpe_diff crosses above +OpenDiffCross and price in range => open UP
// - If vwsharpe_diff crosses below -OpenDiffCross and price in range => open DOWN
func OpenRuleCross(prev, curr Snapshot, cfg Config) (Side, string, bool) {
	prevD := prev.VWSharpeDiff()
	currD := curr.VWSharpeDiff()

	if CrossAbove(prev, curr, cfg.OpenDiffCross) &&
		cfg.OpenPriceMin1 <= curr.PriceUp && curr.PriceUp <= cfg.OpenPriceMax1 {
		return SideUp, fmt.Sprintf(
			"open_rule_cross: diff crossed above %.2f (prev=%.3f curr=%.3f) and price_up=%.3f in [%.2f,%.2f]",
			cfg.OpenDiffCross, prevD, currD, curr.PriceUp, cfg.OpenPriceMin1, cfg.OpenPriceMax1,
		), true
	}

	if CrossBelow(prev, curr, -cfg.OpenDiffCross) &&
		cfg.OpenPriceMin1 <= curr.PriceDown && curr.PriceDown <= cfg.OpenPriceMax1 {
		return SideDown, fmt.Sprintf(
			"open_rule_cross: diff crossed below %.2f (prev=%.3f curr=%.3f) and price_down=%.3f in [%.2f,%.2f]",
			-cfg.OpenDiffCross, prevD, currD, curr.PriceDown, cfg.OpenPriceMin1, cfg.OpenPriceMax1,
		), true
	}

	return "", "", false
}

// OpenRuleExtreme implements the extreme condition rule for opening positions.
// - If vw_sharpe_up > OpenDiffBase and vwsharpe_diff >= OpenDiffExtreme and price_up in range => open UP
// - If vw_sharpe_down < -OpenDiffBase and vwsharpe_diff <= -OpenDiffExtreme and price_down in range => open DOWN
func OpenRuleExtreme(curr Snapshot, cfg Config) (Side, string, bool) {
	d := curr.VWSharpeDiff()
	sup := curr.VWSharpeUp
	sdown := curr.VWSharpeDown

	if sup > cfg.OpenDiffBase && d >= cfg.OpenDiffExtreme &&
		cfg.OpenPriceMin2 <= curr.PriceUp && curr.PriceUp <= cfg.OpenPriceMax2 {
		return SideUp, fmt.Sprintf(
			"open_rule_extreme: diff=%.3f >= %.2f and price_up=%.3f in [%.2f,%.2f]",
			d, cfg.OpenDiffExtreme, curr.PriceUp, cfg.OpenPriceMin2, cfg.OpenPriceMax2,
		), true
	}

	if sdown < -cfg.OpenDiffBase && d <= -cfg.OpenDiffExtreme &&
		cfg.OpenPriceMin2 <= curr.PriceDown && curr.PriceDown <= cfg.OpenPriceMax2 {
		return SideDown, fmt.Sprintf(
			"open_rule_extreme: diff=%.3f <= %.2f and price_down=%.3f in [%.2f,%.2f]",
			d, -cfg.OpenDiffExtreme, curr.PriceDown, cfg.OpenPriceMin2, cfg.OpenPriceMax2,
		), true
	}

	return "", "", false
}

// OpenRuleCheap implements the cheap contract rule for opening positions.
// - If vwsharpe_up >= threshold and price_up cheap => open UP
// - If vwsharpe_down >= threshold and price_down cheap => open DOWN
func OpenRuleCheap(curr Snapshot, cfg Config) (Side, string, bool) {
	sup := curr.VWSharpeUp
	sdown := curr.VWSharpeDown

	if sup > sdown && sup >= cfg.OpenVWSharpeThreshCheap &&
		cfg.OpenPriceMin3 <= curr.PriceUp && curr.PriceUp <= cfg.OpenPriceMax3 {
		return SideUp, fmt.Sprintf(
			"open_rule_cheap: sharpe=%.3f >= %.2f and price_up=%.3f in [%.2f,%.2f]",
			sup, cfg.OpenVWSharpeThreshCheap, curr.PriceUp, cfg.OpenPriceMin3, cfg.OpenPriceMax3,
		), true
	}

	if sdown > sup && sdown >= cfg.OpenVWSharpeThreshCheap &&
		cfg.OpenPriceMin3 <= curr.PriceDown && curr.PriceDown <= cfg.OpenPriceMax3 {
		return SideDown, fmt.Sprintf(
			"open_rule_cheap: sharpe=%.3f >= %.2f and price_down=%.3f in [%.2f,%.2f]",
			sdown, cfg.OpenVWSharpeThreshCheap, curr.PriceDown, cfg.OpenPriceMin3, cfg.OpenPriceMax3,
		), true
	}

	return "", "", false
}

// OpenRuleVWSharpeJump implements the vwsharpe jump rule for opening positions.
// - If vwsharpe_diff >= threshold and vw_up jumps significantly => open UP
// - If vwsharpe_diff <= -threshold and vw_down jumps significantly => open DOWN
func OpenRuleVWSharpeJump(prev, curr Snapshot, cfg Config) (Side, string, bool) {
	d := curr.VWSharpeDiff()
	upJump := curr.VWSharpeUp - prev.VWSharpeUp
	downJump := curr.VWSharpeDown - prev.VWSharpeDown

	if d >= cfg.OpenVWSharpeJumpDiffMin && upJump > cfg.OpenVWSharpeJumpMin &&
		cfg.OpenPriceMin4 <= curr.PriceUp && curr.PriceUp <= cfg.OpenPriceMax4 {
		return SideUp, fmt.Sprintf(
			"open_rule_vwsharpe_jump: diff=%.3f >= %.2f and (vw_up jump=%.3f) > %.2f and price_up=%.3f in [%.2f,%.2f]",
			d, cfg.OpenVWSharpeJumpDiffMin, upJump, cfg.OpenVWSharpeJumpMin, curr.PriceUp, cfg.OpenPriceMin4, cfg.OpenPriceMax4,
		), true
	}

	if d <= -cfg.OpenVWSharpeJumpDiffMin && downJump > cfg.OpenVWSharpeJumpMin &&
		cfg.OpenPriceMin4 <= curr.PriceDown && curr.PriceDown <= cfg.OpenPriceMax4 {
		return SideDown, fmt.Sprintf(
			"open_rule_vwsharpe_jump: diff=%.3f <= %.2f and (vw_down jump=%.3f) > %.2f and price_down=%.3f in [%.2f,%.2f]",
			d, -cfg.OpenVWSharpeJumpDiffMin, downJump, cfg.OpenVWSharpeJumpMin, curr.PriceDown, cfg.OpenPriceMin4, cfg.OpenPriceMax4,
		), true
	}

	return "", "", false
}

// CloseRuleDiffFlip checks if vwsharpe_diff has flipped against position side
func CloseRuleDiffFlip(pos Position, curr Snapshot, cfg Config) (string, bool) {
	d := curr.VWSharpeDiff()

	if pos.Side == SideUp && d < math.Abs(cfg.CloseDiffFlip) {
		return fmt.Sprintf(
			"close_rule_diff_flip: vwsharpe_diff=%.3f < %.2f (UP held)",
			d, cfg.CloseDiffFlip,
		), true
	}

	if pos.Side == SideDown && d > -math.Abs(cfg.CloseDiffFlip) {
		return fmt.Sprintf(
			"close_rule_diff_flip: vwsharpe_diff=%.3f > %.2f (DOWN held)",
			d, -cfg.CloseDiffFlip,
		), true
	}

	return "", false
}

// CloseRuleSideVWSharpeDrop checks if holding side's vwsharpe dropped significantly
func CloseRuleSideVWSharpeDrop(pos Position, curr Snapshot, cfg Config) (string, bool) {
	var base, currVal float64

	if pos.Side == SideUp {
		base = pos.OpenVWSharpeUp
		currVal = curr.VWSharpeUp
	} else {
		base = pos.OpenVWSharpeDown
		currVal = curr.VWSharpeDown
	}

	if !IsValidNumber(base) || base == 0.0 || !IsValidNumber(currVal) {
		return "", false
	}

	frac := (currVal - base) / base
	if frac < -cfg.CloseSideVWSharpeDropFrac {
		side := "up"
		if pos.Side == SideDown {
			side = "down"
		}
		return fmt.Sprintf(
			"close_rule_side_vwsharpe_drop: (vw_%s_curr=%.3f - vw_%s_open=%.3f)/vw_%s_open=%.3f < %.2f",
			side, currVal, side, base, side, frac, -cfg.CloseSideVWSharpeDropFrac,
		), true
	}

	return "", false
}

// CloseRuleNearExpiry checks if position should be closed due to nearing expiry
func CloseRuleNearExpiry(pos Position, curr Snapshot, cfg Config) (string, bool) {
	endUTC, ok := ParseEventEndTime(pos.SlugName)
	if !ok {
		return "", false
	}

	currUTC := curr.CreatedAt.UTC()
	deadline := endUTC.Add(-cfg.CloseSecondsBeforeExpiry)

	if currUTC.After(deadline) || currUTC.Equal(deadline) {
		secsLeft := endUTC.Sub(currUTC).Seconds()
		return fmt.Sprintf(
			"close_rule_near_expiry: secs_left=%.1f <= %v",
			secsLeft, cfg.CloseSecondsBeforeExpiry,
		), true
	}

	return "", false
}

// CloseRuleSlugChanged checks if the slug has changed (market rotation)
func CloseRuleSlugChanged(pos Position, curr Snapshot) (string, bool) {
	if pos.SlugName != curr.SlugName {
		return fmt.Sprintf(
			"close_rule_slug_changed: next_slug=%s (closing at last price of slug=%s)",
			curr.SlugName, pos.SlugName,
		), true
	}
	return "", false
}

// CheckOpenNearExpiry validates that we're not too close to expiry to open
func CheckOpenNearExpiry(curr Snapshot, cfg Config) (string, bool) {
	endUTC, ok := ParseEventEndTime(curr.SlugName)
	if !ok {
		return "", false
	}

	currUTC := curr.CreatedAt.UTC()
	if currUTC.IsZero() {
		currUTC = time.Now().UTC()
	}
	deadline := endUTC.Add(-cfg.OpenSecondsBeforeExpiry)

	if currUTC.After(deadline) || currUTC.Equal(deadline) {
		secsLeft := endUTC.Sub(currUTC).Seconds()
		return fmt.Sprintf(
			"skip_open_near_expiry: secs_left=%.1f <= %v",
			secsLeft, cfg.OpenSecondsBeforeExpiry,
		), true
	}

	return "", false
}
