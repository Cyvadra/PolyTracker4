package db

import "gorm.io/gorm"

// MarketSnapshot stores market characteristics at a point in time for backtesting.
//
// Required fields:
// - slug_name
// - price_up (buy price)
// - price_down
// - vwsharpe_up
// - vwsharpe_down
//
// Note: gorm.Model is embedded to include created_at (CreatedAt).
type MarketSnapshot struct {
	gorm.Model

	SlugName string  `gorm:"index"`
	PriceUp  float64 `gorm:"not null"`
	PriceDown float64 `gorm:"not null"`

	VWSharpeUp   float64 `gorm:"not null"`
	VWSharpeDown float64 `gorm:"not null"`
}

// UserSharpeCacheEntry caches a per-user Sharpe computed from a return curve.
// This is used to avoid repeatedly fetching large curves for active wallets.
type UserSharpeCacheEntry struct {
	ProxyWallet string `gorm:"primaryKey"`

	Sharpe float64 `gorm:"not null"`

	// CurveJSON stores the raw curve payload (optional but useful for debugging).
	CurveJSON   string `gorm:"type:text"`
	CurvePoints int

	FetchedAt int64
	ExpiresAt int64 `gorm:"index"`
}

