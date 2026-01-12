package trading

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"ptracker/internal/utils"
	"ptracker/polymarket/marketapi"

	polymarket_sdk "github.com/0xNetuser/Polymarket-golang/polymarket"
)

// Client provides unified trading operations for Polymarket
type Client struct {
	clob       *polymarket_sdk.ClobClient
	api        *marketapi.Client
	posMgr     *PositionManager
	logger     *slog.Logger
	walletAddr string
}

// NewClient creates a new trading client
func NewClient(clob *polymarket_sdk.ClobClient, api *marketapi.Client, walletAddr string, logger *slog.Logger) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		clob:       clob,
		api:        api,
		posMgr:     NewPositionManager(api, walletAddr),
		logger:     logger,
		walletAddr: walletAddr,
	}
}

// OpenPositionRequest defines parameters for opening a position
type OpenPositionRequest struct {
	Slug    string
	TokenID string
	Price   float64 // Fill price including slippage
	Size    float64 // Number of shares to buy
}

// ClosePositionRequest defines parameters for closing a position
type ClosePositionRequest struct {
	Slug    string
	TokenID string
	Price   float64 // Fill price including slippage
	Size    float64 // If 0, will query actual position size from API
}

// TradeResult contains the result of a trade operation
type TradeResult struct {
	Success   bool
	Size      float64 // Actual size traded
	Price     float64 // Fill price
	Skipped   bool    // True if position was skipped (e.g., FOK error on low price)
	SkipError string  // Reason for skip
}

// OpenPosition opens a new position (BUY order)
func (c *Client) OpenPosition(ctx context.Context, req OpenPositionRequest) (*TradeResult, error) {
	if c.clob == nil {
		return nil, fmt.Errorf("clob client is nil")
	}

	result, err := PlaceOrder(ctx, c.clob, OrderTypeFAK, PlaceOrderRequest{
		TokenID: req.TokenID,
		Side:    Buy,
		Price:   req.Price,
		Size:    req.Size,
	})
	if err != nil {
		// Check for partial fill errors - can retry
		if strings.Contains(err.Error(), "couldn't be fully filled") {
			return &TradeResult{
				Success: false,
			}, err
		}
		return nil, err
	}

	c.logger.Info("position opened",
		"slug", req.Slug,
		"tokenID", req.TokenID,
		"price", req.Price,
		"size", req.Size,
	)

	return &TradeResult{
		Success: result.Success,
		Size:    result.FilledSize,
		Price:   result.AveragePrice,
	}, nil
}

// ClosePosition closes an existing position (SELL order)
// If req.Size is 0, it will first query the actual position size from the API
func (c *Client) ClosePosition(ctx context.Context, req ClosePositionRequest) (*TradeResult, error) {
	if c.clob == nil {
		return nil, fmt.Errorf("clob client is nil")
	}

	size := req.Size

	// If size is 0, query actual position from API
	if size <= 0 {
		positions, err := c.posMgr.FetchPositionsBySlug(ctx, req.Slug)
		if err != nil {
			c.logger.Warn("failed to fetch positions, using cached", "err", err)
			size = c.posMgr.TotalSizeForToken(req.Slug, req.TokenID)
		} else {
			for _, p := range positions {
				if p.TokenID == req.TokenID {
					size = p.Size
					break
				}
			}
		}
	}

	if size <= 0 {
		c.logger.Warn("no position found to close",
			"slug", req.Slug,
			"tokenID", req.TokenID,
		)
		return &TradeResult{
			Success:   true,
			Skipped:   true,
			SkipError: "no position found",
		}, nil
	}

	// Handle low price scenario - if price <= 0.02, FOK may fail
	if req.Price <= 0.02 {
		c.logger.Warn("sell price too low, attempting with minimum price",
			"originalPrice", req.Price,
			"slug", req.Slug,
		)
		req.Price = 0.01 // Use minimum valid price
	}

	result, err := PlaceOrder(ctx, c.clob, OrderTypeFOK, PlaceOrderRequest{
		TokenID: req.TokenID,
		Side:    Sell,
		Price:   req.Price,
		Size:    size,
	})
	if err != nil {
		// Handle FOK error for low prices - position can be considered closed
		if isFOKKilledError(err) && req.Price <= 0.03 {
			c.logger.Warn("FOK order killed at low price, marking position as closed in cache",
				"slug", req.Slug,
				"tokenID", req.TokenID,
				"price", req.Price,
				"err", err,
			)
			c.posMgr.MarkPositionClosed(req.Slug, req.TokenID)
			return &TradeResult{
				Success:   true, // Consider it closed for trading logic
				Size:      size,
				Price:     req.Price,
				Skipped:   true,
				SkipError: "FOK killed at low price - position marked as closed",
			}, nil
		}

		// Handle "not enough balance" error - reduce size and retry
		if strings.Contains(err.Error(), "not enough balance") {
			size = utils.RoundSizeForSell(size)
			return nil, fmt.Errorf("not enough balance for size %v: %w", size, err)
		}

		return nil, err
	}

	c.logger.Info("position closed",
		"slug", req.Slug,
		"tokenID", req.TokenID,
		"price", req.Price,
		"size", size,
	)

	// Update cache
	c.posMgr.MarkPositionClosed(req.Slug, req.TokenID)

	return &TradeResult{
		Success: result.Success,
		Size:    size,
		Price:   req.Price,
	}, nil
}

// SyncPositions fetches current positions from the API and updates cache
func (c *Client) SyncPositions(ctx context.Context, slug string) ([]PositionInfo, error) {
	return c.posMgr.FetchPositionsBySlug(ctx, slug)
}

// GetCachedPositions returns cached positions without API call
func (c *Client) GetCachedPositions(slug string) []PositionInfo {
	return c.posMgr.GetCachedPositions(slug)
}

// GetPositionForToken returns the position for a specific token
func (c *Client) GetPositionForToken(ctx context.Context, slug, tokenID string) (*PositionInfo, error) {
	return c.posMgr.GetPositionForToken(ctx, slug, tokenID)
}

// isFOKKilledError checks if the error is a FOK order killed error
func isFOKKilledError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	return strings.Contains(errStr, "FOK orders are fully filled or killed") ||
		strings.Contains(errStr, "fully filled or killed") ||
		strings.Contains(errStr, "FOK") && strings.Contains(errStr, "killed")
}
