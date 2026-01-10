package marketapi

import (
	"context"
	"fmt"
	"net/url"
)

type ActivityItem struct {
	ProxyWallet   string  `json:"proxyWallet"`
	Timestamp     int64   `json:"timestamp"`
	ConditionID   string  `json:"conditionId"`
	Type          string  `json:"type"`
	Size          float64 `json:"size"`
	UsdcSize      float64 `json:"usdcSize"`
	Price         float64 `json:"price"`
	Asset         string  `json:"asset"`
	Side          string  `json:"side"` // BUY/SELL
	OutcomeIndex  int     `json:"outcomeIndex"`
	Title         string  `json:"title"`
	Slug          string  `json:"slug"`
	Outcome       string  `json:"outcome"`
	Name          string  `json:"name"`
	Pseudonym     string  `json:"pseudonym"`
	ProfileImage  string  `json:"profileImage"`
	TransactionID string  `json:"transactionHash"`
}

func (c *Client) FetchActivity(ctx context.Context, wallet string, limit, offset int) ([]ActivityItem, error) {
	u := fmt.Sprintf("https://data-api.polymarket.com/activity?user=%s&limit=%d&offset=%d", url.QueryEscape(wallet), limit, offset)
	var resp []ActivityItem
	if err := c.getJSON(ctx, u, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}
