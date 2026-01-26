package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ptracker/internal/cache"
	"ptracker/internal/db"
	"ptracker/internal/monitor"
	"ptracker/polymarket/marketapi"
	"ptracker/polymarket/marketws"
)

func main() {
	var (
		slugArg  = flag.String("slug", "btc", "Polymarket market slug shorthand (e.g. btc) or full slug")
		dbPath   = flag.String("db", "monitor.sqlite", "sqlite db path")
		cacheTTL = flag.Duration("sharpe-cache-ttl", 50*time.Minute, "sharpe cache TTL")
	)
	flag.Parse()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	gdb, err := db.OpenSQLite(db.SQLiteConfig{Path: *dbPath})
	if err != nil {
		slog.Error("failed to open database", "err", err)
		os.Exit(1)
	}

	api := marketapi.NewClient()

	// Resolve slug for the current 15m window
	slug := monitor.ResolveSlug(*slugArg, time.Now())
	slog.Info("monitoring market", "slug", slug)

	market, err := api.FetchMarketBySlug(ctx, slug)
	if err != nil {
		slog.Error("failed to fetch market", "err", err)
		os.Exit(1)
	}

	if len(market.ClobTokenIDs) < 2 {
		slog.Error("market is not binary", "tokens", len(market.ClobTokenIDs))
		os.Exit(1)
	}

	userSharpeCache := cache.NewUserSharpeCache(gdb, *cacheTTL)
	userSharpeCache.Interval = "1w" // Requirement: 1W sharpe ratio
	userSharpeCache.Fidelity = "1h"
	userSharpeCache.MaxSteps = 10_000

	liveWS := marketws.NewLiveClient()
	events, err := liveWS.TradeEvents(ctx, slug)
	if err != nil {
		slog.Error("failed to start live events", "err", err)
		os.Exit(1)
	}

	slog.Info("websocket connected, waiting for trades...")

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				slog.Info("live events channel closed")
				return
			}

			// Calculate/Fetch sharpe ratio
			sharpes, err := userSharpeCache.GetOrFetchBatch(ctx, api, []string{ev.ProxyWallet})
			if err != nil {
				slog.Warn("failed to fetch sharpe", "wallet", ev.ProxyWallet, "err", err)
			}

			sr := 0.0
			if s, ok := sharpes[ev.ProxyWallet]; ok {
				sr = s
			}

			// Format activity time
			activityTime := time.Now().Format("15:04:05")
			if ev.Timestamp > 0 {
				activityTime = time.Unix(ev.Timestamp, 0).Format("15:04:05")
			}

			// Unify to "Up" (OutcomeIndex 0)
			displaySize := ev.Size
			displayPrice := ev.Price
			if ev.OutcomeIndex == 1 {
				displaySize = -ev.Size
				displayPrice = 1.0 - ev.Price
			}

			// Determine outcome label (always use the first outcome's name for unification)
			outcome := "Up"
			if len(market.Outcomes) > 0 {
				outcome = market.Outcomes[0]
			}

			// Format user name (truncate wallet if too long)
			userName := ev.ProxyWallet
			if len(userName) > 8 {
				userName = userName[:4] + "..." + userName[len(userName)-4:]
			}

			// Output like: [15:04:05] userXX BUY -19.00 Up @0.6800, sharpe ratio: 2.522
			fmt.Printf("[%s] %-12s %-4s %8.2f %-6s @%.4f, sharpe ratio: %.3f\n",
				activityTime, userName, ev.Side, displaySize, outcome, displayPrice, sr)
		}
	}
}
