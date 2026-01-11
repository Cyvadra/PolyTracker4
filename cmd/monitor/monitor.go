package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ptracker/internal/monitor"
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
	)
	flag.Parse()

	if *slug == "" {
		slog.Error("missing --slug")
		os.Exit(2)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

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
	}); err != nil {
		slog.Error("monitor exited", "err", err)
		os.Exit(1)
	}
}
