package analysis

import (
	"math"
	"regexp"
	"strconv"
	"time"
)

// Side represents trading direction
type Side string

const (
	SideUp   Side = "UP"
	SideDown Side = "DOWN"
)

// Snapshot represents a point-in-time market state
type Snapshot struct {
	CreatedAt    time.Time
	SlugName     string
	PriceUp      float64
	PriceDown    float64
	VWSharpeUp   float64
	VWSharpeDown float64
}

// VWSharpeDiff returns vwsharpe_up - vwsharpe_down
func (s Snapshot) VWSharpeDiff() float64 {
	return s.VWSharpeUp - s.VWSharpeDown
}

// Position represents an open trading position
type Position struct {
	Side             Side
	SlugName         string
	OpenedAt         time.Time
	OpenFillPrice    float64 // includes slippage
	OpenMarkPrice    float64 // raw market price at open
	Qty              float64
	OpenVWSharpeUp   float64
	OpenVWSharpeDown float64
	OpenVWSharpeDiff float64
	OpenReason       string

	// Token info for live trading
	TokenID string
}

// Trade represents a completed trade (opened and closed)
type Trade struct {
	Side              Side
	SlugName          string
	OpenedAt          time.Time
	ClosedAt          time.Time
	OpenMarkPrice     float64
	OpenFillPrice     float64
	CloseMarkPrice    float64
	CloseFillPrice    float64
	Qty               float64
	NotionalSpent     float64
	Proceeds          float64
	PnL               float64
	OpenVWSharpeUp    float64
	OpenVWSharpeDown  float64
	OpenVWSharpeDiff  float64
	CloseVWSharpeUp   float64
	CloseVWSharpeDown float64
	CloseVWSharpeDiff float64
	OpenReason        string
	CloseReason       string
}

// Signal represents a trading signal
type Signal struct {
	Action   SignalAction
	Side     Side
	Reason   string
	Snapshot Snapshot
}

// SignalAction represents what action to take
type SignalAction string

const (
	SignalNone  SignalAction = "NONE"
	SignalOpen  SignalAction = "OPEN"
	SignalClose SignalAction = "CLOSE"
)

// Utility functions

var (
	slugRe         = regexp.MustCompile(`.*-(\d+)m-(\d+)$`)
	slugFallbackRe = regexp.MustCompile(`.*-(\d+)$`)
)

// ParseEventEndTime extracts the end time from a slug name.
// End time = timestamp in slug + duration minutes (e.g., '-15m-<epoch>').
func ParseEventEndTime(slugName string) (time.Time, bool) {
	m := slugRe.FindStringSubmatch(slugName)
	if m != nil {
		mins, _ := strconv.ParseInt(m[1], 10, 64)
		epoch, _ := strconv.ParseInt(m[2], 10, 64)
		return time.Unix(epoch+mins*60, 0).UTC(), true
	}

	m2 := slugFallbackRe.FindStringSubmatch(slugName)
	if m2 != nil {
		epoch, _ := strconv.ParseInt(m2[1], 10, 64)
		// default 15m if not encoded
		return time.Unix(epoch+15*60, 0).UTC(), true
	}

	return time.Time{}, false
}

// IsNaN checks if a float is NaN
func IsNaN(x float64) bool {
	return math.IsNaN(x)
}

// IsValidNumber checks if a float is valid (not NaN, not Inf)
func IsValidNumber(x float64) bool {
	return !math.IsNaN(x) && !math.IsInf(x, 0)
}

// IsValidQuote checks if price and vwsharpe are valid for trading
func IsValidQuote(price, vwSharpe float64, cfg Config) bool {
	if !IsValidNumber(price) || !IsValidNumber(vwSharpe) {
		return false
	}
	if cfg.IgnoreIfPriceZeroOrNaN && price <= 0.0 {
		return false
	}
	if cfg.IgnoreIfVWSharpeNaN && IsNaN(vwSharpe) {
		return false
	}
	return true
}

// FillBuyPrice calculates the buy fill price including slippage
func FillBuyPrice(markPrice, slippage float64) float64 {
	if !IsValidNumber(markPrice) {
		return math.NaN()
	}
	return math.Min(0.99, markPrice+slippage)
}

// FillSellPrice calculates the sell fill price including slippage
func FillSellPrice(markPrice, slippage float64) float64 {
	if !IsValidNumber(markPrice) {
		return 0.0
	}
	return math.Max(markPrice-slippage, 0.01)
}

// GetMarkPrice returns the appropriate price for a given side
func GetMarkPrice(snapshot Snapshot, side Side) float64 {
	if side == SideUp {
		return snapshot.PriceUp
	}
	return snapshot.PriceDown
}
