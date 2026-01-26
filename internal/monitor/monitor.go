package monitor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"text/tabwriter"
	"time"

	"gorm.io/gorm"

	"ptracker/internal/analysis"
	"ptracker/internal/cache"
	"ptracker/internal/db"
	"ptracker/internal/leaderboard"
	"ptracker/internal/metrics"
	"ptracker/internal/stream"
	"ptracker/polymarket/marketapi"
	"ptracker/polymarket/marketws"
)

type Config struct {
	Slug string

	TopHoldersLimit int
	TopNToPrint     int

	SQLitePath string

	// PollTopHoldersInterval is how frequently we poll the data-api TopHolders endpoint.
	PollTopHoldersInterval time.Duration

	// RecordInterval is how frequently we persist snapshot rows.
	RecordInterval time.Duration

	// SharpeCacheTTL controls expiration for per-user Sharpe cache.
	SharpeCacheTTL time.Duration

	// SharpeCurve controls which user-pnl curve to fetch and how many return steps to use.
	SharpeInterval string
	SharpeFidelity string
	SharpeSteps    int

	// API rate limits.
	ClientConcurrency int
	ClientQPS         float64

	// Trading integration
	Trader        *analysis.LiveTrader
	TradingCfg    *analysis.Config
	WalletAddress string // Wallet address for position management
}

func ResolveSlug(input string, now time.Time) string {
	s := strings.TrimSpace(strings.ToLower(input))
	if s == "" {
		return input
	}
	// If it looks like a full slug already, keep it.
	if strings.Contains(s, "-") {
		return input
	}

	// Shorthand like "btc" -> "<asset>-updown-15m-<startTs>"
	// Polymarket slugs use the START timestamp of the 15-minute window.
	// We choose the nearest upcoming 15-minute window by taking (now+1m),
	// rounding UP to the next 15-minute boundary (endTs), then subtracting 15 minutes.
	t := now.Add(1 * time.Minute).Unix()
	const step = int64(15 * 60) // 900s
	endTs := ((t + step - 1) / step) * step
	startTs := endTs - step
	return fmt.Sprintf("%s-updown-15m-%d", s, startTs)
}

var errSwitchSlug = errors.New("switch slug")

func splitSlugTimestamp(slug string) (string, int64, bool) {
	idx := strings.LastIndex(slug, "-")
	if idx == -1 {
		return "", 0, false
	}
	prefix := slug[:idx]
	tsStr := slug[idx+1:]
	startTs, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return "", 0, false
	}
	return prefix, startTs, true
}

func parseSlugStart(slug string) (int64, bool) {
	_, startTs, ok := splitSlugTimestamp(slug)
	return startTs, ok
}

func advanceSlug(currentSlug, baseSlug string) string {
	prefix, startTs, ok := splitSlugTimestamp(currentSlug)
	if !ok {
		return ResolveSlug(baseSlug, time.Now())
	}
	const step = int64(15 * 60)
	return fmt.Sprintf("%s-%d", prefix, startTs+step)
}

func Run(ctx context.Context, cfg Config) error {
	if cfg.Slug == "" {
		return fmt.Errorf("slug is required")
	}
	if cfg.TopHoldersLimit <= 0 {
		cfg.TopHoldersLimit = 60
	}
	if cfg.TopNToPrint <= 0 {
		cfg.TopNToPrint = 10
	}
	if cfg.SQLitePath == "" {
		cfg.SQLitePath = "monitor.sqlite"
	}
	if cfg.PollTopHoldersInterval <= 0 {
		cfg.PollTopHoldersInterval = 1 * time.Second
	}
	if cfg.RecordInterval <= 0 {
		cfg.RecordInterval = 20 * time.Second
	}
	if cfg.SharpeCacheTTL <= 0 {
		cfg.SharpeCacheTTL = 50 * time.Minute
	}
	if cfg.SharpeInterval == "" {
		cfg.SharpeInterval = "all"
	}
	if cfg.SharpeFidelity == "" {
		cfg.SharpeFidelity = "1h"
	}
	if cfg.SharpeSteps <= 0 {
		cfg.SharpeSteps = 10_000
	}
	if cfg.ClientConcurrency <= 0 {
		cfg.ClientConcurrency = 8
	}
	if cfg.ClientQPS <= 0 {
		cfg.ClientQPS = 8
	}

	logger := slog.Default()
	gdb, err := db.OpenSQLite(db.SQLiteConfig{Path: cfg.SQLitePath})
	if err != nil {
		return err
	}
	api := marketapi.NewClientWithOptions(marketapi.ClientOptions{
		MaxConcurrent: cfg.ClientConcurrency,
		QPS:           cfg.ClientQPS,
	})

	slugBase := cfg.Slug
	slug := ResolveSlug(slugBase, time.Now())
	for {
		startTs, ok := parseSlugStart(slug)
		if !ok {
			logger.Warn("slug does not include timestamp, using current window start", "slug", slug)
			startTs = time.Now().Unix()
		}

		deadline := time.Unix(startTs+14*60, 0)
		if time.Now().After(deadline) {
			next := advanceSlug(slug, slugBase)
			logger.Info("slug already past its window, advancing", "from", slug, "to", next)
			slug = next
			continue
		}

		if err := monitorSlug(ctx, cfg, gdb, api, slug, deadline, logger); err != nil {
			if errors.Is(err, errSwitchSlug) {
				next := advanceSlug(slug, slugBase)
				logger.Info("timestamp window expired forcing slug rotation", "from", slug, "to", next)
				slug = next
				continue
			}
			return err
		}
		return nil
	}
}

func monitorSlug(ctx context.Context, cfg Config, gdb *gorm.DB, api *marketapi.Client, slug string, switchDeadline time.Time, logger *slog.Logger) error {
	logger = logger.With("slug", slug)

	switchDuration := time.Until(switchDeadline)
	if switchDuration <= 0 {
		return errSwitchSlug
	}

	logger.Info("fetch market")
	market, err := api.FetchMarketBySlug(ctx, slug)
	if err != nil {
		return fmt.Errorf("fetch market: %w", err)
	}
	if len(market.ClobTokenIDs) < 2 || len(market.Outcomes) < 2 {
		return fmt.Errorf("market is not binary; outcomes=%d tokens=%d", len(market.Outcomes), len(market.ClobTokenIDs))
	}

	// Set market info on trader if enabled
	if cfg.Trader != nil {
		// Set API client for position management
		if cfg.WalletAddress != "" {
			cfg.Trader.SetAPI(api, cfg.WalletAddress)
		}
		cfg.Trader.SetMarket(market.Slug, market.ClobTokenIDs[0], market.ClobTokenIDs[1])
		logger.Info("trading enabled for market",
			"tokenIDUp", market.ClobTokenIDs[0],
			"tokenIDDown", market.ClobTokenIDs[1],
			"walletAddress", cfg.WalletAddress,
		)

		// Sync initial positions from API
		if cfg.WalletAddress != "" {
			if err := cfg.Trader.SyncPositionsFromAPI(ctx); err != nil {
				logger.Warn("initial position sync failed", "err", err)
			}
		}
	}

	state := leaderboard.NewState()
	userSharpeCache := cache.NewUserSharpeCache(gdb, cfg.SharpeCacheTTL)
	userSharpeCache.Interval = cfg.SharpeInterval
	userSharpeCache.Fidelity = cfg.SharpeFidelity
	userSharpeCache.MaxSteps = cfg.SharpeSteps

	logger.Info("initial poll top holders", "conditionId", market.ConditionID, "limit", cfg.TopHoldersLimit)
	initial, err := api.FetchTopHoldersByOutcomeFresh(ctx, market.ConditionID, cfg.TopHoldersLimit)
	if err != nil {
		return fmt.Errorf("fetch top holders: %w", err)
	}
	state.ResetFromTopHolders(initial)
	baselineEpoch := atomic.Int64{}
	baselineEpoch.Store(time.Now().Unix())

	slugCtx, slugCancel := context.WithCancel(ctx)
	switchTimer := time.NewTimer(switchDuration)
	defer func() {
		slugCancel()
		switchTimer.Stop()
	}()

	var ws marketws.MarketClient
	if err := ws.Init(slugCtx, marketws.Config{
		AssetIDs:      []string{market.ClobTokenIDs[0], market.ClobTokenIDs[1]},
		MessageBuffer: 512,
	}); err != nil {
		return fmt.Errorf("init websocket: %w", err)
	}
	defer func() { _ = ws.Close(context.Background()) }()

	var wsApplied atomic.Int64
	var lastPriceUp atomic.Value        // float64
	var lastPriceDown atomic.Value      // float64
	var lastVWUp atomic.Value           // float64
	var lastVWDown atomic.Value         // float64
	var lastTradePriceUp atomic.Value   // float64
	var lastTradePriceDown atomic.Value // float64

	lastPriceUp.Store(float64(0))
	lastPriceDown.Store(float64(0))
	lastVWUp.Store(float64(math.NaN()))
	lastVWDown.Store(float64(math.NaN()))
	lastTradePriceUp.Store(float64(0))
	lastTradePriceDown.Store(float64(0))

	var wg sync.WaitGroup
	cleanup := func(err error) error {
		slugCancel()
		wg.Wait()

		// Force close any open position on shutdown
		if cfg.Trader != nil {
			priceUp := lastPriceUp.Load().(float64)
			priceDown := lastPriceDown.Load().(float64)
			vwUp := lastVWUp.Load().(float64)
			vwDown := lastVWDown.Load().(float64)

			finalSnapshot := analysis.Snapshot{
				CreatedAt:    time.Now().UTC(),
				SlugName:     market.Slug,
				PriceUp:      priceUp,
				PriceDown:    priceDown,
				VWSharpeUp:   vwUp,
				VWSharpeDown: vwDown,
			}
			if closeErr := cfg.Trader.ForceClosePosition(context.Background(), finalSnapshot); closeErr != nil {
				logger.Warn("failed to force close position on shutdown", "err", closeErr)
			}
		}

		return err
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(cfg.PollTopHoldersInterval)
		defer ticker.Stop()
		for {
			select {
			case <-slugCtx.Done():
				return
			case <-ticker.C:
				holders, err := api.FetchTopHoldersByOutcomeFresh(slugCtx, market.ConditionID, cfg.TopHoldersLimit)
				if err != nil {
					logger.Warn("poll top holders failed", "err", err)
					continue
				}

				fp := fingerprintTopHolders(holders)
				if fp != state.BaselineHash() {
					state.ResetFromTopHolders(holders)
					baselineEpoch.Store(time.Now().Unix())
					logger.Info("baseline updated from api", "hash", fp)
				}
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-slugCtx.Done():
				return
			case msg, ok := <-ws.Messages():
				if !ok {
					return
				}
				ev, ok := stream.ParseTradeEvent(msg.Raw)
				if !ok {
					continue
				}
				epoch := baselineEpoch.Load()
				if ev.Timestamp != 0 && ev.Timestamp < epoch {
					continue
				}
				if ev.Price > 0 && strings.ToUpper(string(ev.Side)) == string(leaderboard.SideBuy) {
					switch ev.OutcomeIndex {
					case 0:
						lastTradePriceUp.Store(ev.Price)
					case 1:
						lastTradePriceDown.Store(ev.Price)
					}
				}

				if state.ApplyTrade(ev) {
					wsApplied.Add(1)
				}
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(cfg.RecordInterval)
		defer ticker.Stop()
		for {
			select {
			case <-slugCtx.Done():
				return
			case <-ticker.C:
				var (
					priceUp   float64
					priceDown float64
					errUp     error
					errDown   error
				)
				if p, ok := loadLatestTradePrice(lastTradePriceUp); ok {
					priceUp = p
				} else {
					priceUp, errUp = api.FetchBestPriceBUY(slugCtx, market.ClobTokenIDs[0])
				}
				if p, ok := loadLatestTradePrice(lastTradePriceDown); ok {
					priceDown = p
				} else {
					priceDown, errDown = api.FetchBestPriceBUY(slugCtx, market.ClobTokenIDs[1])
				}
				if errUp != nil || errDown != nil {
					logger.Warn("fetch prices failed", "errUp", errUp, "errDown", errDown)
				}
				if priceUp > 0 {
					lastPriceUp.Store(priceUp)
				}
				if priceDown > 0 {
					lastPriceDown.Store(priceDown)
				}

				wallets := state.WalletsUnion()
				sharpes, err := userSharpeCache.GetOrFetchBatch(slugCtx, api, wallets)
				if err != nil {
					logger.Warn("fetch sharpes failed", "err", err)
					continue
				}

				upH := state.All(0)
				downH := state.All(1)
				upHS := make([]metrics.HolderShares, 0, len(upH))
				downHS := make([]metrics.HolderShares, 0, len(downH))
				for _, h := range upH {
					upHS = append(upHS, metrics.HolderShares{ProxyWallet: h.ProxyWallet, Shares: h.Shares})
				}
				for _, h := range downH {
					downHS = append(downHS, metrics.HolderShares{ProxyWallet: h.ProxyWallet, Shares: h.Shares})
				}

				vwUp, _ := metrics.ValueWeightedSharpe(upHS, priceUp, sharpes)
				vwDown, _ := metrics.ValueWeightedSharpe(downHS, priceDown, sharpes)
				lastVWUp.Store(vwUp)
				lastVWDown.Store(vwDown)

				if priceUp == 0 || priceDown == 0 || math.IsNaN(vwUp) || math.IsNaN(vwDown) {
					logger.Debug("snapshot skipped because data is not reliable", "priceUp", priceUp, "priceDown", priceDown, "vwUp", vwUp, "vwDown", vwDown)
					continue
				}

				row := db.MarketSnapshot{
					SlugName:     market.Slug,
					PriceUp:      priceUp,
					PriceDown:    priceDown,
					VWSharpeUp:   vwUp,
					VWSharpeDown: vwDown,
				}
				if err := gdb.WithContext(slugCtx).Create(&row).Error; err != nil {
					logger.Warn("persist snapshot failed", "err", err)
				}

				// Process snapshot for trading signals
				if cfg.Trader != nil {
					snapshot := analysis.Snapshot{
						CreatedAt:    time.Now().UTC(),
						SlugName:     market.Slug,
						PriceUp:      priceUp,
						PriceDown:    priceDown,
						VWSharpeUp:   vwUp,
						VWSharpeDown: vwDown,
					}
					if err := cfg.Trader.ProcessSnapshot(slugCtx, snapshot); err != nil {
						logger.Warn("trading signal processing failed", "err", err)
					}
				}
			}
		}
	}()

	printTicker := time.NewTicker(1 * time.Second)
	defer printTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return cleanup(ctx.Err())
		case <-switchTimer.C:
			return cleanup(errSwitchSlug)
		case <-printTicker.C:
			priceUp := lastPriceUp.Load().(float64)
			priceDown := lastPriceDown.Load().(float64)
			vwUp := lastVWUp.Load().(float64)
			vwDown := lastVWDown.Load().(float64)

			fmt.Println()
			fmt.Printf("Market: %s\nSlug: %s\nConditionID: %s\n", market.Question, market.Slug, market.ConditionID)
			fmt.Printf("Prices (best BUY): up=%.4f down=%.4f\n", priceUp, priceDown)
			fmt.Printf("VWSharpe: up=%s down=%s | ws_applied=%d | baseline_hash=%s\n",
				fmtFloatMaybe(vwUp), fmtFloatMaybe(vwDown), wsApplied.Load(), state.BaselineHash(),
			)

			// Print trading status if enabled
			if cfg.Trader != nil {
				pos := cfg.Trader.GetPosition()
				summary := cfg.Trader.Summary()
				if pos != nil {
					fmt.Printf("Position: %s @ %.4f (opened: %s)\n",
						pos.Side, pos.OpenFillPrice, pos.OpenedAt.Format("15:04:05"))
				} else {
					fmt.Println("Position: FLAT")
				}
				fmt.Printf("Trading: trades=%d wins=%d losses=%d pnl=%+.4f\n",
					summary.Trades, summary.Wins, summary.Losses, summary.TotalPnL)
			}

			printTopHolders(os.Stdout, market.Outcomes, state, cfg.TopNToPrint)
		}
	}
}

func printTopHolders(w *os.File, outcomes []string, state *leaderboard.State, n int) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	defer func() { _ = tw.Flush() }()

	fmt.Fprintln(tw, "Side\tRank\tWallet\tName\tShares")
	for outcomeIdx := 0; outcomeIdx < 2; outcomeIdx++ {
		label := fmt.Sprintf("outcome[%d]", outcomeIdx)
		if outcomeIdx >= 0 && outcomeIdx < len(outcomes) {
			label = outcomes[outcomeIdx]
		}
		top := state.TopN(outcomeIdx, n)
		for i, h := range top {
			name := h.Name
			if name == "" {
				name = h.Pseudonym
			}
			if name == "" {
				name = h.ProxyWallet
			}
			fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%.4f\n", label, i+1, h.ProxyWallet, truncate(name, 16), h.Shares)
		}
	}
}

func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func fmtFloatMaybe(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "NaN"
	}
	return fmt.Sprintf("%.4f", v)
}

func loadLatestTradePrice(v atomic.Value) (float64, bool) {
	raw := v.Load()
	price, ok := raw.(float64)
	if !ok || math.IsNaN(price) || math.IsInf(price, 0) || price <= 0 {
		return 0, false
	}
	return price, true
}

func fingerprintTopHolders(byOutcome map[int][]marketapi.Holder) string {
	rows := make([]string, 0, 1024)
	for outcomeIdx, holders := range byOutcome {
		for _, h := range holders {
			rows = append(rows, fmt.Sprintf("%d|%s|%.8f", outcomeIdx, h.ProxyWallet, h.Shares))
		}
	}
	sort.Strings(rows)
	sum := sha256.Sum256([]byte(strings.Join(rows, "\n")))
	return hex.EncodeToString(sum[:])
}
