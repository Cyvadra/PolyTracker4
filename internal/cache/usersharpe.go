package cache

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"ptracker/internal/db"
	"ptracker/internal/metrics"
	"ptracker/polymarket/marketapi"

	"gorm.io/gorm"
)

type UserSharpeCache struct {
	gdb *gorm.DB

	ttl time.Duration

	// Curve fetch params (Polymarket user-pnl API).
	Interval string
	Fidelity string

	// MaxSteps is the number of return steps used to compute sharpe (e.g. 10_000).
	MaxSteps int
}

func NewUserSharpeCache(gdb *gorm.DB, ttl time.Duration) *UserSharpeCache {
	if ttl <= 0 {
		ttl = 50 * time.Minute
	}
	return &UserSharpeCache{
		gdb:      gdb,
		ttl:      ttl,
		Interval: "all",
		Fidelity: "1h",
		MaxSteps: 10_000,
	}
}

func (c *UserSharpeCache) GetOrFetchBatch(
	ctx context.Context,
	client *marketapi.Client,
	wallets []string,
) (map[string]float64, error) {
	now := time.Now().Unix()

	out := make(map[string]float64, len(wallets))

	// Load non-expired in one query.
	var cached []db.UserSharpeCacheEntry
	if err := c.gdb.WithContext(ctx).
		Where("proxy_wallet IN ? AND expires_at > ?", wallets, now).
		Find(&cached).Error; err != nil {
		return nil, fmt.Errorf("load user sharpe cache: %w", err)
	}
	for _, e := range cached {
		out[e.ProxyWallet] = e.Sharpe
	}

	// Determine misses.
	misses := make([]string, 0, len(wallets))
	for _, w := range wallets {
		if w == "" {
			continue
		}
		if _, ok := out[w]; !ok {
			misses = append(misses, w)
		}
	}
	if len(misses) == 0 {
		return out, nil
	}
	// slog.Info("user sharpe cache miss", "misses", len(misses))

	// Fetch with bounded concurrency.
	const workers = 8
	type result struct {
		wallet string
		sharpe float64
		entry  db.UserSharpeCacheEntry
		err    error
	}

	jobs := make(chan string)
	results := make(chan result)

	var wg sync.WaitGroup
	worker := func() {
		defer wg.Done()
		for wallet := range jobs {
			select {
			case <-ctx.Done():
				results <- result{wallet: wallet, err: ctx.Err()}
				continue
			default:
			}

			curve, err := client.FetchUserPnLCurve(ctx, wallet, c.Interval, c.Fidelity)
			if err != nil {
				results <- result{wallet: wallet, err: fmt.Errorf("fetch user pnl curve: %w", err)}
				continue
			}

			points := make([]float64, 0, len(curve))
			for _, p := range curve {
				points = append(points, p.P)
			}

			sh, ok := metrics.SharpeFromCurve(points, c.MaxSteps)
			if !ok {
				// Provide a conservative default instead of failing the whole batch.
				sh = 0.4
			}

			curveJSON, _ := json.Marshal(curve)
			fetchedAt := time.Now().Unix()
			entry := db.UserSharpeCacheEntry{
				ProxyWallet: wallet,
				Sharpe:      sh,
				CurveJSON:   string(curveJSON),
				CurvePoints: len(curve),
				FetchedAt:   fetchedAt,
				ExpiresAt:   fetchedAt + int64(c.ttl.Seconds()),
			}

			results <- result{wallet: wallet, sharpe: sh, entry: entry}
		}
	}

	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go worker()
	}
	go func() {
		defer close(results)
		for _, w := range misses {
			jobs <- w
		}
		close(jobs)
		wg.Wait()
	}()

	toUpsert := make([]db.UserSharpeCacheEntry, 0, len(misses))
	for r := range results {
		if r.err != nil {
			slog.Warn("fetch sharpe failed", "wallet", r.wallet, "err", r.err)
			continue
		}
		out[r.wallet] = r.sharpe
		toUpsert = append(toUpsert, r.entry)
	}

	if len(toUpsert) > 0 {
		if err := c.gdb.WithContext(ctx).Save(&toUpsert).Error; err != nil {
			slog.Warn("upsert sharpe cache failed", "err", err)
		}
	}

	return out, nil
}
