package marketapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

type ClientOptions struct {
	MaxConcurrent int     // max in-flight requests
	QPS           float64 // requests per second
}

const topHoldersCacheTTL = 15 * time.Second

type holdersCacheEntry struct {
	result    map[int][]Holder
	expiresAt time.Time
}

type Client struct {
	http *http.Client
	ua   string

	sem               chan struct{}
	tokens            chan struct{}
	stop              func()
	topHoldersCache   map[string]holdersCacheEntry
	topHoldersCacheMu sync.RWMutex
}

func NewClient() *Client {
	return NewClientWithOptions(ClientOptions{MaxConcurrent: 3, QPS: 3})
}

func NewClientWithOptions(opts ClientOptions) *Client {
	if opts.MaxConcurrent <= 0 {
		opts.MaxConcurrent = 10
	}
	if opts.QPS <= 0 {
		opts.QPS = 5
	}

	// Slightly more explicit transport timeouts to reduce TLS handshake stalls.
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   25,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	c := &Client{
		http: &http.Client{
			Timeout:   20 * time.Second,
			Transport: tr,
		},
		ua:              "polyprob-mvp/0.1",
		sem:             make(chan struct{}, opts.MaxConcurrent),
		stop:            func() {},
		topHoldersCache: make(map[string]holdersCacheEntry),
	}

	// Token bucket for QPS limiting (burst ~= ceil(QPS)).
	burst := int(math.Ceil(opts.QPS))
	if burst < 1 {
		burst = 1
	}
	c.tokens = make(chan struct{}, burst)
	for i := 0; i < burst; i++ {
		c.tokens <- struct{}{}
	}

	interval := time.Duration(float64(time.Second) / opts.QPS)
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	var once sync.Once
	done := make(chan struct{})
	c.stop = func() {
		once.Do(func() {
			close(done)
			ticker.Stop()
		})
	}
	go func() {
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				select {
				case c.tokens <- struct{}{}:
				default:
					// bucket full
				}
			}
		}
	}()

	return c
}

func (c *Client) FetchMarketBySlug(ctx context.Context, slug string) (Market, error) {
	u := fmt.Sprintf("https://gamma-api.polymarket.com/markets/slug/%s", url.PathEscape(slug))
	var raw marketBySlugResponse
	if err := c.getJSON(ctx, u, &raw); err != nil {
		return Market{}, err
	}

	outcomes, err := parseOutcomes(raw.Outcomes)
	if err != nil {
		return Market{}, fmt.Errorf("parse outcomes: %w", err)
	}

	clobTokenIDs, err := parseClobTokenIDs(raw.ClobTokenIDs)
	if err != nil {
		return Market{}, fmt.Errorf("parse clobTokenIds: %w", err)
	}

	outcomePrices, err := parseOutcomePrices(raw.OutcomePrices)
	if err != nil {
		return Market{}, fmt.Errorf("parse outcomePrices: %w", err)
	}

	// Expect alignment between outcomes and clobTokenIds.
	if len(clobTokenIDs) != len(outcomes) {
		return Market{}, fmt.Errorf("clobTokenIds length mismatch outcomes: %d vs %d", len(clobTokenIDs), len(outcomes))
	}
	if len(outcomePrices) != len(outcomes) {
		return Market{}, fmt.Errorf("outcomePrices length mismatch outcomes: %d vs %d", len(outcomePrices), len(outcomes))
	}
	return Market{
		Slug:          raw.Slug,
		Question:      raw.Question,
		ConditionID:   raw.ConditionID,
		Outcomes:      outcomes,
		ClobTokenIDs:  clobTokenIDs,
		OutcomePrices: outcomePrices,
	}, nil
}

type clobPriceResponse struct {
	Price string `json:"price"`
}

func (c *Client) FetchBestPrice(ctx context.Context, tokenID string, side string) (float64, error) {
	u := fmt.Sprintf("https://clob.polymarket.com/price?token_id=%s&side=%s", url.QueryEscape(tokenID), side)
	var resp clobPriceResponse
	if err := c.getJSON(ctx, u, &resp); err != nil {
		return 0, err
	}
	if resp.Price == "" {
		return 0, fmt.Errorf("empty price")
	}
	p, err := strconv.ParseFloat(resp.Price, 64)
	if err != nil {
		return 0, fmt.Errorf("parse price %q: %w", resp.Price, err)
	}
	if math.IsNaN(p) || math.IsInf(p, 0) || p < 0 {
		return 0, fmt.Errorf("invalid price: %v", p)
	}
	return p, nil
}

func (c *Client) FetchBestPriceBUY(ctx context.Context, tokenID string) (float64, error) {
	return c.FetchBestPrice(ctx, tokenID, "BUY")
}

func (c *Client) FetchBestPriceSELL(ctx context.Context, tokenID string) (float64, error) {
	return c.FetchBestPrice(ctx, tokenID, "SELL")
}

func (c *Client) FetchTopHoldersByOutcome(ctx context.Context, conditionID string, limit int) (map[int][]Holder, error) {
	if cached, ok := c.getCachedTopHolders(conditionID); ok {
		return cached, nil
	}

	out, err := c.fetchTopHoldersByOutcome(ctx, conditionID, limit)
	if err != nil {
		return nil, err
	}

	c.storeTopHoldersCache(conditionID, out)
	return out, nil
}

// FetchTopHoldersByOutcomeFresh bypasses the in-memory cache.
// Monitor-style consumers (polling every second) should use this.
func (c *Client) FetchTopHoldersByOutcomeFresh(ctx context.Context, conditionID string, limit int) (map[int][]Holder, error) {
	return c.fetchTopHoldersByOutcome(ctx, conditionID, limit)
}

func (c *Client) fetchTopHoldersByOutcome(ctx context.Context, conditionID string, limit int) (map[int][]Holder, error) {
	u := fmt.Sprintf("https://data-api.polymarket.com/holders?market=%s&limit=%d", url.QueryEscape(conditionID), limit)
	var resp []holdersResponse
	if err := c.getJSON(ctx, u, &resp); err != nil {
		return nil, err
	}
	out := map[int][]Holder{}
	for _, tokenGroup := range resp {
		for _, h := range tokenGroup.Holders {
			out[h.OutcomeIndex] = append(out[h.OutcomeIndex], Holder{
				ProxyWallet: h.ProxyWallet,
				Name:        h.Name,
				Pseudonym:   h.Pseudonym,
				Outcome:     h.OutcomeIndex,
				Shares:      h.Amount,
			})
		}
	}
	return out, nil
}

func (c *Client) FetchLeaderboardAllTime(ctx context.Context, wallet string) (LeaderboardAllTime, error) {
	// Minimal call; Polymarket returns an array with 0 or 1 element when user= is provided.
	u := fmt.Sprintf("https://data-api.polymarket.com/v1/leaderboard?timePeriod=all&orderBy=VOL&limit=1&offset=0&category=overall&user=%s", url.QueryEscape(wallet))
	var resp []leaderboardResponse
	if err := c.getJSON(ctx, u, &resp); err != nil {
		return LeaderboardAllTime{}, err
	}
	if len(resp) == 0 {
		return LeaderboardAllTime{ProxyWallet: wallet, PnLUSD: 0, VolumeUSD: 0, Rank: ""}, nil
	}
	return LeaderboardAllTime{
		ProxyWallet: resp[0].ProxyWallet,
		UserName:    resp[0].UserName,
		Rank:        resp[0].Rank,
		VolumeUSD:   resp[0].Vol,
		PnLUSD:      resp[0].PnL,
	}, nil
}

func (c *Client) FetchUserPnLCurve1W(ctx context.Context, wallet string) ([]PnLPoint, error) {
	return c.FetchUserPnLCurve(ctx, wallet, "1w", "1h")
}

// FetchUserPnLCurve fetches a user's PnL curve from the user-pnl API.
// interval examples: 1w, 1m, all (depends on server support)
// fidelity examples: 1h, 1m (depends on server support)
func (c *Client) FetchUserPnLCurve(ctx context.Context, wallet string, interval string, fidelity string) ([]PnLPoint, error) {
	if interval == "" {
		interval = "1w"
	}
	if fidelity == "" {
		fidelity = "1h"
	}
	u := fmt.Sprintf(
		"https://user-pnl-api.polymarket.com/user-pnl?user_address=%s&interval=%s&fidelity=%s",
		url.QueryEscape(wallet),
		url.QueryEscape(interval),
		url.QueryEscape(fidelity),
	)
	var resp []pnlPointResponse
	if err := c.getJSON(ctx, u, &resp); err != nil {
		return nil, err
	}
	out := make([]PnLPoint, 0, len(resp))
	for _, p := range resp {
		out = append(out, PnLPoint{T: p.T, P: p.P})
	}
	return out, nil
}

// FetchJSON 是一个公共方法，用于获取任意 JSON 数据
func (c *Client) FetchJSON(ctx context.Context, url string, dst any) error {
	return c.getJSON(ctx, url, dst)
}

func (c *Client) getJSON(ctx context.Context, url string, dst any) error {
	var lastErr error
	// Retry policy: 3 total attempts.
	// After 1st failure: wait 5s; after 2nd failure: wait 10s; after 3rd failure: return error.
	retryDelays := []time.Duration{5 * time.Second, 10 * time.Second}

	for attempt := 0; attempt < 3; attempt++ {
		// If caller has already timed out/cancelled, don't keep retrying/sleeping.
		if err := ctx.Err(); err != nil {
			return err
		}

		err := func() error {
			release, err := c.acquire(ctx)
			if err != nil {
				return err
			}
			defer release()

			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return err
			}
			req.Header.Set("User-Agent", c.ua)
			req.Header.Set("Accept", "application/json")

			resp, err := c.http.Do(req)
			if err != nil {
				return err
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return errors.New(string(body))
			}
			if err := json.Unmarshal(body, dst); err != nil {
				return fmt.Errorf("unmarshal %s: %w", url, err)
			}
			return nil
		}()
		if err == nil {
			return nil
		}
		lastErr = err

		// Delay before next retry (if any), respecting ctx cancellation.
		if attempt < len(retryDelays) {
			t := time.NewTimer(retryDelays[attempt])
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
				// continue
			}
		}
		continue
	}
	return fmt.Errorf("request failed after retries: %s: %w", url, lastErr)
}

func cloneHoldersMap(src map[int][]Holder) map[int][]Holder {
	if src == nil {
		return nil
	}
	out := make(map[int][]Holder, len(src))
	for k, v := range src {
		out[k] = append([]Holder(nil), v...)
	}
	return out
}

func (c *Client) getCachedTopHolders(conditionID string) (map[int][]Holder, bool) {
	now := time.Now()
	c.topHoldersCacheMu.Lock()
	defer c.topHoldersCacheMu.Unlock()
	c.evictExpiredTopHoldersLocked(now)

	entry, ok := c.topHoldersCache[conditionID]
	if !ok {
		return nil, false
	}
	if now.After(entry.expiresAt) {
		delete(c.topHoldersCache, conditionID)
		return nil, false
	}
	return cloneHoldersMap(entry.result), true
}

func (c *Client) storeTopHoldersCache(conditionID string, holders map[int][]Holder) {
	now := time.Now()
	c.topHoldersCacheMu.Lock()
	defer c.topHoldersCacheMu.Unlock()
	c.evictExpiredTopHoldersLocked(now)

	c.topHoldersCache[conditionID] = holdersCacheEntry{
		result:    cloneHoldersMap(holders),
		expiresAt: now.Add(topHoldersCacheTTL),
	}
}

func (c *Client) evictExpiredTopHoldersLocked(now time.Time) {
	for key, entry := range c.topHoldersCache {
		if now.After(entry.expiresAt) {
			delete(c.topHoldersCache, key)
		}
	}
}

func (c *Client) acquire(ctx context.Context) (func(), error) {
	// Concurrency slot.
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	// QPS token.
	select {
	case <-c.tokens:
		// ok
	case <-ctx.Done():
		<-c.sem
		return nil, ctx.Err()
	}

	released := false
	return func() {
		if released {
			return
		}
		released = true
		<-c.sem
	}, nil
}
