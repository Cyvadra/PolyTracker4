package marketapi

import (
	"context"
	"fmt"
	"net/url"
)

// Position represents a user's position as returned by the Polymarket data API.
// This is useful for basic portfolio/position management workflows.
type Position struct {
	ProxyWallet        string  `json:"proxyWallet"`
	Asset              string  `json:"asset"`
	ConditionID        string  `json:"conditionId"`
	Size               float64 `json:"size"`
	AvgPrice           float64 `json:"avgPrice"`
	InitialValue       float64 `json:"initialValue"`
	CurrentValue       float64 `json:"currentValue"`
	CashPnL            float64 `json:"cashPnl"`
	PercentPnL         float64 `json:"percentPnl"`
	TotalBought        float64 `json:"totalBought"`
	RealizedPnL        float64 `json:"realizedPnl"`
	PercentRealizedPnL float64 `json:"percentRealizedPnl"`
	CurrentPrice       float64 `json:"curPrice"`
	Redeemable         bool    `json:"redeemable"`
	Mergeable          bool    `json:"mergeable"`
	Title              string  `json:"title"`
	Slug               string  `json:"slug"`
	Icon               string  `json:"icon"`
	EventID            string  `json:"eventId"`
	EventSlug          string  `json:"eventSlug"`
	Outcome            string  `json:"outcome"`
	OutcomeIndex       int     `json:"outcomeIndex"`
	OppositeOutcome    string  `json:"oppositeOutcome"`
	OppositeAsset      string  `json:"oppositeAsset"`
	EndDate            string  `json:"endDate"`
	NegativeRisk       bool    `json:"negativeRisk"`
}

// FetchPositions fetches current positions for a wallet.
func (c *Client) FetchPositions(ctx context.Context, wallet string, limit int, offset int) ([]Position, error) {
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	u := fmt.Sprintf(
		"https://data-api.polymarket.com/positions?user=%s&sortBy=CURRENT&sortDirection=DESC&sizeThreshold=0.01&limit=%d&offset=%d",
		url.QueryEscape(wallet),
		limit,
		offset,
	)
	var positions []Position
	if err := c.FetchJSON(ctx, u, &positions); err != nil {
		return nil, err
	}
	return positions, nil
}

