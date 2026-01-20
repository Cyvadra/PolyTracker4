package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ptracker/internal/analysis"
	"ptracker/internal/monitor"
	"ptracker/polymarket/session"
)

func main() {
	var (
		slug              = flag.String("slug", "", "Polymarket market slug (required)")
		limit             = flag.Int("limit", 60, "TopHolders limit (API poll)")
		topN              = flag.Int("topn", 10, "TopN holders to print per side")
		dbPath            = flag.String("db", "monitor.sqlite", "sqlite db path")
		pollInterval      = flag.Duration("poll", 1*time.Second, "TopHolders poll interval")
		recordInterval    = flag.Duration("record", 20*time.Second, "snapshot record interval")
		cacheTTL          = flag.Duration("sharpe-cache-ttl", 50*time.Minute, "sharpe cache TTL")
		curveInterval     = flag.String("sharpe-interval", "all", "user-pnl interval for sharpe curve (e.g. all, 1w)")
		curveFidelity     = flag.String("sharpe-fidelity", "1h", "user-pnl fidelity for sharpe curve (e.g. 1h)")
		curveSteps        = flag.Int("sharpe-steps", 10_000, "number of return steps used to compute sharpe")
		clientConcurrency = flag.Int("client-concurrency", 8, "max concurrent API requests")
		clientQPS         = flag.Float64("client-qps", 8, "API QPS limit")

		// Live trading flags
		enableTrading    = flag.Bool("trade", false, "enable live trading")
		dryRun           = flag.Bool("dry-run", false, "dry run mode (no actual orders)")
		positionNotional = flag.Float64("position-size", 5.0, "position notional size in USD")
		slippage         = flag.Float64("slippage", 0.01, "slippage for order fills")
		envPath          = flag.String("env", ".env", "path to .env file for trading credentials")
		paramsPath       = flag.String("params", "params.yaml", "path to strategy params YAML file")

		// Trading strategy thresholds (override defaults)
		openDiffCross           = flag.Float64("open-diff-cross", 1.3, "vwsharpe diff threshold for cross rule")
		openDiffExtreme         = flag.Float64("open-diff-extreme", 1.3, "vwsharpe diff threshold for extreme rule")
		openDiffBase            = flag.Float64("open-diff-base", 0.7, "vwsharpe threshold on the side for extreme rule")
		openVWSharpeThreshCheap = flag.Float64("open-vwsharpe-cheap", 1.5, "vwsharpe threshold for cheap rule")
		closeVWSharpeDrop       = flag.Float64("close-vwsharpe-drop", 0.1, "fractional drop to trigger close")
		openSecsBeforeExpiry    = flag.Int("open-secs-before-expiry", 240, "seconds before expiry to stop opening")
		closeSecsBeforeExpiry   = flag.Int("close-secs-before-expiry", 100, "seconds before expiry to close")

		// Rule toggles
		enableRuleCross        = flag.Bool("rule-cross", true, "enable cross rule")
		enableRuleExtreme      = flag.Bool("rule-extreme", true, "enable extreme rule")
		enableRuleCheap        = flag.Bool("rule-cheap", true, "enable cheap rule")
		enableRuleVWSharpeJump = flag.Bool("rule-vwsharpe-jump", true, "enable vwsharpe jump rule")
		enableRuleCloseDiff    = flag.Bool("rule-close-diff", false, "enable diff flip close rule")
	)
	flag.Parse()

	if *slug == "" {
		slog.Error("missing --slug")
		os.Exit(2)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// Build trading config (start with defaults or load from file)
	var tradingCfg analysis.Config
	if _, err := os.Stat(*paramsPath); err == nil {
		slog.Info("loading strategy params from file", "path", *paramsPath)
		var loadErr error
		tradingCfg, loadErr = analysis.LoadConfig(*paramsPath)
		if loadErr != nil {
			slog.Warn("failed to load params from file, using defaults", "err", loadErr)
			tradingCfg = analysis.DefaultConfig()
		}
	} else {
		tradingCfg = analysis.DefaultConfig()
	}

	// Override with flags if explicitly set (simple check: if flag value differs from DefaultConfig)
	// Note: In Go flag package, there isn't a direct way to see if a flag was *explicitly* set.
	// We'll just apply flags as overrides.
	tradingCfg.PositionNotionalUSD = *positionNotional
	tradingCfg.Slippage = *slippage

	// Only override if the flag value is different from DefaultConfig's default,
	// OR if the user expects flags to ALWAYS override.
	// For simplicity, let's just apply all flags. This means flags take precedence over YAML.
	if isFlagPassed("open-diff-cross") {
		tradingCfg.OpenDiffCross = *openDiffCross
	}
	if isFlagPassed("open-diff-extreme") {
		tradingCfg.OpenDiffExtreme = *openDiffExtreme
	}
	if isFlagPassed("open-diff-base") {
		tradingCfg.OpenDiffBase = *openDiffBase
	}
	if isFlagPassed("open-vwsharpe-cheap") {
		tradingCfg.OpenVWSharpeThreshCheap = *openVWSharpeThreshCheap
	}
	if isFlagPassed("close-vwsharpe-drop") {
		tradingCfg.CloseSideVWSharpeDropFrac = *closeVWSharpeDrop
	}
	if isFlagPassed("open-secs-before-expiry") {
		tradingCfg.OpenSecondsBeforeExpiry = time.Duration(*openSecsBeforeExpiry) * time.Second
	}
	if isFlagPassed("close-secs-before-expiry") {
		tradingCfg.CloseSecondsBeforeExpiry = time.Duration(*closeSecsBeforeExpiry) * time.Second
	}
	if isFlagPassed("rule-cross") {
		tradingCfg.EnableRuleCross = *enableRuleCross
	}
	if isFlagPassed("rule-extreme") {
		tradingCfg.EnableRuleExtreme = *enableRuleExtreme
	}
	if isFlagPassed("rule-cheap") {
		tradingCfg.EnableRuleCheap = *enableRuleCheap
	}
	if isFlagPassed("rule-vwsharpe-jump") {
		tradingCfg.EnableRuleVWSharpeJump = *enableRuleVWSharpeJump
	}
	if isFlagPassed("rule-close-diff") {
		tradingCfg.EnableRuleCloseDiffFlip = *enableRuleCloseDiff
	}

	// Initialize trading session if trading is enabled
	var trader *analysis.LiveTrader
	var walletAddress string
	if *enableTrading {
		if !*dryRun {
			// Load trading credentials
			account, err := session.NewAccount(ctx, session.Options{EnvPath: *envPath})
			if err != nil {
				slog.Error("failed to load trading account", "err", err)
				os.Exit(2)
			}
			trader = analysis.NewLiveTrader(tradingCfg, account.ClobClient, slog.Default(), false)
			walletAddress = account.WalletAddress
			slog.Info("live trading enabled", "wallet", account.WalletAddress)
		} else {
			trader = analysis.NewLiveTrader(tradingCfg, nil, slog.Default(), true)
			slog.Info("dry-run trading enabled")
		}
	}

	if err := monitor.Run(ctx, monitor.Config{
		Slug:                   *slug,
		TopHoldersLimit:        *limit,
		TopNToPrint:            *topN,
		SQLitePath:             *dbPath,
		PollTopHoldersInterval: *pollInterval,
		RecordInterval:         *recordInterval,
		SharpeCacheTTL:         *cacheTTL,
		SharpeInterval:         *curveInterval,
		SharpeFidelity:         *curveFidelity,
		SharpeSteps:            *curveSteps,
		ClientConcurrency:      *clientConcurrency,
		ClientQPS:              *clientQPS,

		// Trading integration
		Trader:        trader,
		TradingCfg:    &tradingCfg,
		WalletAddress: walletAddress,
	}); err != nil {
		slog.Error("monitor exited", "err", err)
		os.Exit(1)
	}

	// Print trading summary on exit
	if trader != nil {
		summary := trader.Summary()
		slog.Info("trading summary",
			"trades", summary.Trades,
			"wins", summary.Wins,
			"losses", summary.Losses,
			"winRate", summary.WinRate,
			"totalPnL", summary.TotalPnL,
			"avgPnL", summary.AvgPnL,
			"hasOpenPosition", summary.HasOpen,
		)
	}
}

func isFlagPassed(name string) bool {
	found := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}
