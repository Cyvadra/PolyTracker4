package analysis

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	polymarket_sdk "github.com/0xNetuser/Polymarket-golang/polymarket"

	"ptracker/internal/utils"
	"ptracker/polymarket/marketapi"
	"ptracker/polymarket/trading"
)

// LiveTrader manages live trading based on analysis signals
type LiveTrader struct {
	mu     sync.Mutex
	cfg    Config
	clob   *polymarket_sdk.ClobClient
	logger *slog.Logger
	dryRun bool

	// Trading client for unified operations
	tradingClient *trading.Client
	api           *marketapi.Client
	walletAddr    string

	// Current state (cache)
	position *Position
	prev     *Snapshot

	// Market info
	tokenIDUp   string
	tokenIDDown string
	slug        string

	// Completed trades for reporting
	trades []Trade

	// Position sync state
	lastPositionSync time.Time
}

// NewLiveTrader creates a new live trader
func NewLiveTrader(cfg Config, clob *polymarket_sdk.ClobClient, logger *slog.Logger, dryRun bool) *LiveTrader {
	if logger == nil {
		logger = slog.Default()
	}
	return &LiveTrader{
		cfg:    cfg,
		clob:   clob,
		logger: logger,
		dryRun: dryRun,
		trades: make([]Trade, 0),
	}
}

// SetAPI sets the market API client and wallet address for position management
func (t *LiveTrader) SetAPI(api *marketapi.Client, walletAddr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.api = api
	t.walletAddr = walletAddr
	if api != nil && t.clob != nil {
		t.tradingClient = trading.NewClient(t.clob, api, walletAddr, t.logger)
	}
}

// SetMarket sets the current market token IDs and slug
func (t *LiveTrader) SetMarket(slug, tokenIDUp, tokenIDDown string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.slug = slug
	t.tokenIDUp = tokenIDUp
	t.tokenIDDown = tokenIDDown

	// Clear previous position cache when switching markets
	t.position = nil
	t.prev = nil
}

// SyncPositionsFromAPI syncs position state from Polymarket API
// This should be called at the start of each trading round
func (t *LiveTrader) SyncPositionsFromAPI(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.dryRun || t.tradingClient == nil || t.slug == "" {
		return nil
	}

	positions, err := t.tradingClient.SyncPositions(ctx, t.slug)
	if err != nil {
		t.logger.Warn("failed to sync positions from API", "err", err, "slug", t.slug)
		return err
	}

	t.lastPositionSync = time.Now()

	// Check if we have an existing position for our tokens
	for _, p := range positions {
		if p.TokenID == t.tokenIDUp || p.TokenID == t.tokenIDDown {
			// We have an open position from API
			side := SideUp
			if p.TokenID == t.tokenIDDown {
				side = SideDown
			}

			// Only update if we don't have a cached position or sizes differ significantly
			if t.position == nil || math.Abs(t.position.Qty-p.Size) > 0.5 {
				t.logger.Info("synced position from API",
					"side", side,
					"tokenID", p.TokenID,
					"size", p.Size,
					"avgPrice", p.AvgPrice,
					"cached_size", func() float64 {
						if t.position != nil {
							return t.position.Qty
						}
						return 0
					}(),
				)

				if t.position == nil {
					// Create position from API data
					t.position = &Position{
						Side:          side,
						SlugName:      t.slug,
						OpenedAt:      time.Now().UTC(), // Approximate
						OpenFillPrice: p.AvgPrice,
						OpenMarkPrice: p.AvgPrice,
						Qty:           p.Size,
						TokenID:       p.TokenID,
					}
				} else {
					// Update existing position with actual size from API
					t.position.Qty = p.Size
				}
			}
			return nil
		}
	}

	// No position found in API - clear cache if we thought we had one
	if t.position != nil {
		t.logger.Info("position not found in API, clearing cache",
			"slug", t.slug,
			"cachedTokenID", t.position.TokenID,
		)
		t.position = nil
	}

	return nil
}

// GetPosition returns the current position (if any)
func (t *LiveTrader) GetPosition() *Position {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.position == nil {
		return nil
	}
	posCopy := *t.position
	return &posCopy
}

// GetTrades returns completed trades
func (t *LiveTrader) GetTrades() []Trade {
	t.mu.Lock()
	defer t.mu.Unlock()
	result := make([]Trade, len(t.trades))
	copy(result, t.trades)
	return result
}

// ProcessSnapshot evaluates a new market snapshot and executes trades if needed
func (t *LiveTrader) ProcessSnapshot(ctx context.Context, curr Snapshot) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	// Sync positions from API at the start of each round (every 30 seconds)
	if !t.dryRun && t.tradingClient != nil && time.Since(t.lastPositionSync) > 30*time.Second {
		// Unlock for API call to avoid deadlock
		t.mu.Unlock()
		if err := t.SyncPositionsFromAPI(ctx); err != nil {
			t.logger.Warn("position sync failed", "err", err)
		}
		t.mu.Lock()
	}

	// Need at least one previous snapshot for comparisons
	if t.prev == nil {
		t.prev = &curr
		t.logger.Debug("first snapshot stored", "slug", curr.SlugName)
		return nil
	}

	signal := EvaluateSignal(*t.prev, curr, t.position, t.cfg)

	switch signal.Action {
	case SignalClose:
		if err := t.executeClose(ctx, curr, signal.Reason, 0); err != nil {
			return fmt.Errorf("execute close: %w", err)
		}

	case SignalOpen:
		if err := t.executeOpen(ctx, curr, signal.Side, signal.Reason, 0); err != nil {
			return fmt.Errorf("execute open: %w", err)
		}
	}

	t.prev = &curr
	return nil
}

// executeOpen opens a new position
func (t *LiveTrader) executeOpen(ctx context.Context, curr Snapshot, side Side, reason string, countRetry int) error {
	if t.position != nil {
		return fmt.Errorf("already have a position")
	}

	markPrice := GetMarkPrice(curr, side)
	vwSharpe := curr.VWSharpeUp
	if side == SideDown {
		vwSharpe = curr.VWSharpeDown
	}

	// Validate quote
	if !IsValidQuote(markPrice, vwSharpe, t.cfg) {
		t.logger.Warn("skip open: invalid quote",
			"side", side,
			"slug", curr.SlugName,
			"mark", markPrice,
			"vwSharpe", vwSharpe,
		)
		return nil
	}

	entryFill := FillBuyPrice(markPrice, t.cfg.Slippage)
	entryFill = utils.RoundPrice(entryFill)
	if !IsValidNumber(entryFill) || entryFill <= 0.0 {
		t.logger.Warn("skip open: bad entry fill",
			"side", side,
			"slug", curr.SlugName,
			"mark", markPrice,
			"fill", entryFill,
		)
		return nil
	}

	qty := t.cfg.PositionNotionalUSD / entryFill
	qty = utils.RoundSize(qty)

	// Get the token ID for this side
	tokenID := t.tokenIDUp
	if side == SideDown {
		tokenID = t.tokenIDDown
	}

	t.logger.Info("OPEN signal",
		"side", side,
		"slug", curr.SlugName,
		"mark", fmt.Sprintf("%.2f", markPrice),
		"fill", fmt.Sprintf("%.4f", entryFill),
		"qty", fmt.Sprintf("%.2f", qty),
		"vwUp", fmt.Sprintf("%.3f", curr.VWSharpeUp),
		"vwDown", fmt.Sprintf("%.3f", curr.VWSharpeDown),
		"diff", fmt.Sprintf("%.3f", curr.VWSharpeDiff()),
		"reason", reason,
		"dryRun", t.dryRun,
	)

	var result *trading.TradeResult
	result = &trading.TradeResult{Success: true, Size: qty, Price: entryFill}
	if !t.dryRun && t.clob != nil && tokenID != "" {
		var err error

		if t.tradingClient != nil {
			// Use unified trading client
			result, err = t.tradingClient.OpenPosition(ctx, trading.OpenPositionRequest{
				Slug:    t.slug,
				TokenID: tokenID,
				Price:   entryFill,
				Size:    qty,
			})
		} else {
			// Fallback to direct order placement
			res, err := trading.PlaceOrder(ctx, t.clob, trading.OrderTypeFAK, trading.PlaceOrderRequest{
				TokenID: tokenID,
				Side:    trading.Buy,
				Price:   entryFill,
				Size:    qty,
			})
			if err == nil && res != nil {
				result = &trading.TradeResult{Success: res.Success, Size: res.FilledSize, Price: res.AveragePrice}
			} else {
				t.logger.Error("open order failed", "err", err, "price", entryFill, "size", qty)
			}
		}

		if err != nil {
			t.logger.Error("order failed", "err", err)
			if strings.Contains(err.Error(), "couldn't be fully filled") {
				if countRetry > 4 {
					return err
				}
				time.Sleep(1 * time.Second)
				time.Sleep(time.Duration(countRetry) * time.Second)
				return t.executeOpen(ctx, curr, side, reason, countRetry+1)
			}
			return err
		}
		t.logger.Info("order executed", "result", result)
	}

	// Record position in cache
	t.position = &Position{
		Side:             side,
		SlugName:         curr.SlugName,
		OpenedAt:         time.Now().UTC(),
		OpenFillPrice:    result.Price,
		OpenMarkPrice:    markPrice,
		Qty:              result.Size,
		OpenVWSharpeUp:   curr.VWSharpeUp,
		OpenVWSharpeDown: curr.VWSharpeDown,
		OpenVWSharpeDiff: curr.VWSharpeDiff(),
		OpenReason:       reason,
		TokenID:          tokenID,
	}

	return nil
}

// executeClose closes the current position
func (t *LiveTrader) executeClose(ctx context.Context, curr Snapshot, reason string, countRetry int) error {
	if t.position == nil {
		return fmt.Errorf("no position to close")
	}

	pos := t.position
	markPrice := GetMarkPrice(curr, pos.Side)
	closeFill := FillSellPrice(markPrice, t.cfg.Slippage)
	closeFill = utils.RoundPrice(closeFill)

	t.logger.Info("CLOSE signal",
		"side", pos.Side,
		"slug", pos.SlugName,
		"mark", fmt.Sprintf("%.4f", markPrice),
		"fill", fmt.Sprintf("%.4f", closeFill),
		"cachedQty", fmt.Sprintf("%.4f", pos.Qty),
		"reason", reason,
		"dryRun", t.dryRun,
	)

	actualQty := pos.Qty

	if !t.dryRun && t.clob != nil && pos.TokenID != "" {
		var result *trading.TradeResult
		var err error

		if t.tradingClient != nil {
			// Use unified trading client - it will query actual position size from API
			result, err = t.tradingClient.ClosePosition(ctx, trading.ClosePositionRequest{
				Slug:    t.slug,
				TokenID: pos.TokenID,
				Price:   closeFill,
				Size:    0, // Let the client query actual size from API
			})

			if err == nil && result != nil {
				actualQty = result.Size

				// Handle skipped positions (e.g., FOK error at low price)
				if result.Skipped {
					t.logger.Warn("position close skipped",
						"reason", result.SkipError,
						"slug", pos.SlugName,
						"tokenID", pos.TokenID,
					)
					// Still record as closed in our tracking
				}
			} else {
				t.logger.Error("client close order failed", "err", err, "price", closeFill, "size", pos.Qty)
			}
		} else {
			// Fallback to direct order placement
			res, err := trading.PlaceOrder(ctx, t.clob, trading.OrderTypeFOK, trading.PlaceOrderRequest{
				TokenID: pos.TokenID,
				Side:    trading.Sell,
				Price:   closeFill,
				Size:    pos.Qty,
			})
			if err == nil && res != nil {
				result = &trading.TradeResult{Success: res.Success, Size: res.FilledSize, Price: res.AveragePrice}
			} else {
				t.logger.Error("fallback close order failed", "err", err, "price", closeFill, "size", pos.Qty)
			}
		}

		if err != nil {
			t.logger.Error("close order failed", "err", err)

			// Handle FOK error at low prices - mark as closed and continue
			if isFOKKilledError(err) && closeFill <= 0.03 {
				t.logger.Warn("FOK order killed at low price, marking position as closed",
					"slug", pos.SlugName,
					"tokenID", pos.TokenID,
					"price", closeFill,
				)
				// Continue to record trade and clear position
			} else if strings.Contains(err.Error(), "not enough balance") {
				t.position.Qty = math.Floor(t.position.Qty)
				return t.executeClose(ctx, curr, reason, countRetry)
			} else {
				if countRetry > 4 {
					return err
				}
				time.Sleep(1 * time.Second)
				time.Sleep(time.Duration(countRetry) * time.Second)
				return t.executeClose(ctx, curr, reason, countRetry+1)
			}
		}

		if result != nil {
			t.logger.Info("close order executed", "result", result, "actualQty", actualQty)
		}
	}

	// Calculate PnL using actual quantity
	proceeds := actualQty * closeFill
	pnl := proceeds - t.cfg.PositionNotionalUSD

	// Record completed trade
	trade := Trade{
		Side:              pos.Side,
		SlugName:          pos.SlugName,
		OpenedAt:          pos.OpenedAt,
		ClosedAt:          time.Now().UTC(),
		OpenMarkPrice:     pos.OpenMarkPrice,
		OpenFillPrice:     pos.OpenFillPrice,
		CloseMarkPrice:    markPrice,
		CloseFillPrice:    closeFill,
		Qty:               actualQty,
		NotionalSpent:     t.cfg.PositionNotionalUSD,
		Proceeds:          proceeds,
		PnL:               pnl,
		OpenVWSharpeUp:    pos.OpenVWSharpeUp,
		OpenVWSharpeDown:  pos.OpenVWSharpeDown,
		OpenVWSharpeDiff:  pos.OpenVWSharpeDiff,
		CloseVWSharpeUp:   curr.VWSharpeUp,
		CloseVWSharpeDown: curr.VWSharpeDown,
		CloseVWSharpeDiff: curr.VWSharpeDiff(),
		OpenReason:        pos.OpenReason,
		CloseReason:       reason,
	}
	t.trades = append(t.trades, trade)

	// Clear position cache
	t.position = nil

	return nil
}

// ForceClosePosition closes any open position (e.g., on shutdown)
func (t *LiveTrader) ForceClosePosition(ctx context.Context, curr Snapshot) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.position == nil {
		return nil
	}

	return t.executeClose(ctx, curr, "force_close_shutdown", 0)
}

// Summary returns trading statistics
func (t *LiveTrader) Summary() TradingSummary {
	t.mu.Lock()
	defer t.mu.Unlock()

	var totalPnL float64
	var wins, losses int

	for _, trade := range t.trades {
		totalPnL += trade.PnL
		if trade.PnL > 0 {
			wins++
		} else {
			losses++
		}
	}

	winRate := 0.0
	if len(t.trades) > 0 {
		winRate = float64(wins) / float64(len(t.trades))
	}

	avgPnL := 0.0
	if len(t.trades) > 0 {
		avgPnL = totalPnL / float64(len(t.trades))
	}

	return TradingSummary{
		Trades:   len(t.trades),
		Wins:     wins,
		Losses:   losses,
		WinRate:  winRate,
		TotalPnL: totalPnL,
		AvgPnL:   avgPnL,
		HasOpen:  t.position != nil,
	}
}

// TradingSummary contains summary statistics
type TradingSummary struct {
	Trades   int
	Wins     int
	Losses   int
	WinRate  float64
	TotalPnL float64
	AvgPnL   float64
	HasOpen  bool
}

// isFOKKilledError checks if the error is a FOK order killed error
func isFOKKilledError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	return strings.Contains(errStr, "FOK orders are fully filled or killed") ||
		strings.Contains(errStr, "fully filled or killed") ||
		(strings.Contains(errStr, "FOK") && strings.Contains(errStr, "killed"))
}
