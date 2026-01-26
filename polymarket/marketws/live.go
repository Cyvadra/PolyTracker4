package marketws

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"ptracker/internal/leaderboard"
	"ptracker/internal/stream"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	defaultLiveWSURL = "wss://ws-live-data.polymarket.com/"
)

// LiveClient manages a connection to the Polymarket Live Data websocket feed.
type LiveClient struct {
	url string
}

// NewLiveClient creates a new LiveClient.
func NewLiveClient() *LiveClient {
	return &LiveClient{
		url: defaultLiveWSURL,
	}
}

// TradeEvents returns a channel of TradeEvents for the given event slug.
// It connects to the live websocket, subscribes to the activity topic,
// and parses incoming matches into TradeEvents.
func (c *LiveClient) TradeEvents(ctx context.Context, eventSlug string) (<-chan leaderboard.TradeEvent, error) {
	opts := &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Origin": []string{"https://polymarket.com"},
			"User-Agent": []string{
				"Mozilla/5.0 (Linux; Android 6.0; Nexus 5 Build/MRA58N) " +
					"AppleWebKit/537.36 (KHTML, like Gecko) " +
					"Chrome/144.0.0.0 Mobile Safari/537.36",
			},
			"Cache-Control":   []string{"no-cache"},
			"Accept-Language": []string{"en-IN,en;q=0.9,zh-CN;q=0.8,zh;q=0.7,en-GB;q=0.6,en-US;q=0.5"},
			"Pragma":          []string{"no-cache"},
		},
	}

	conn, _, err := websocket.Dial(ctx, c.url, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to dial live data ws: %w", err)
	}

	// Prepare subscription
	filterObj := map[string]string{
		"event_slug": eventSlug,
	}
	filterJSON, _ := json.Marshal(filterObj)

	sub := map[string]any{
		"action": "subscribe",
		"subscriptions": []map[string]any{
			{
				"topic":   "activity",
				"type":    "orders_matched",
				"filters": string(filterJSON),
			},
		},
	}

	if err := wsjson.Write(ctx, conn, sub); err != nil {
		conn.Close(websocket.StatusAbnormalClosure, "subscription failed")
		return nil, fmt.Errorf("failed to subscribe to live data: %w", err)
	}

	out := make(chan leaderboard.TradeEvent, 100)

	go func() {
		defer close(out)
		defer conn.Close(websocket.StatusNormalClosure, "done")

		// Ping loop or keepalive handled by github.com/coder/websocket?
		// Actually, we might need a ping for this specific server if it doesn't use standard WS pings.
		// But usually it does.

		for {
			_, msg, err := conn.Read(ctx)
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn("live data ws connection closed", "err", err)
				}
				return
			}

			// Parse TradeEvent
			ev, ok := stream.ParseTradeEvent(msg)
			if !ok {
				continue
			}

			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()

	return out, nil
}
