package marketws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	defaultWSURL        = "wss://ws-subscriptions-clob.polymarket.com"
	defaultPingInterval = 10 * time.Second
	defaultBufferSize   = 32
)

// Credentials holds keys that the websocket API can require.
// Market channel subscriptions do not strictly need auth, but keeping them here
// makes it easy to extend to the user channel later.
type Credentials struct {
	APIKey     string
	Secret     string
	Passphrase string
}

// Config carries initialization arguments for a market websocket client.
type Config struct {
	// AssetIDs are the token IDs whose book updates should be delivered.
	// At least one ID is required.
	AssetIDs []string

	// WSURL overrides the default websocket endpoint.
	WSURL string

	// Credentials are optional authentication elements.
	Credentials *Credentials

	// CustomFeatureEnabled toggles the optional custom feature flag.
	CustomFeatureEnabled bool

	// MessageBuffer sizes the channel that delivers streaming updates.
	MessageBuffer int

	// PingInterval controls how frequently the client pings the server.
	PingInterval time.Duration
}

// MarketChannelMessage wraps the raw payload coming from Polymarket.
type MarketChannelMessage struct {
	Raw  json.RawMessage
	Type string
}

// MarketClient manages a websocket connection to the market channel.
type MarketClient struct {
	mu       sync.Mutex
	cfg      Config
	conn     *websocket.Conn
	messages chan MarketChannelMessage
	cancel   context.CancelFunc
}

// Init connects to the websocket endpoint and subscribes to the configured token(s).
// The provided context can be used to cancel the startup, though the client owns
// the connection lifetime once Init succeeds.
func (c *MarketClient) Init(ctx context.Context, cfg Config) error {
	if len(cfg.AssetIDs) == 0 {
		return errors.New("at least one asset ID is required")
	}
	if cfg.WSURL == "" {
		cfg.WSURL = defaultWSURL
	}
	if cfg.MessageBuffer <= 0 {
		cfg.MessageBuffer = defaultBufferSize
	}
	if cfg.PingInterval <= 0 {
		cfg.PingInterval = defaultPingInterval
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.conn != nil {
		return errors.New("market client already initialized")
	}

	ctx, cancel := context.WithCancel(ctx)
	conn, _, err := websocket.Dial(ctx, strings.TrimRight(cfg.WSURL, "/")+"/ws/market", nil)
	if err != nil {
		cancel()
		return fmt.Errorf("dial websocket: %w", err)
	}

	c.conn = conn
	c.cancel = cancel
	c.cfg = cfg
	c.messages = make(chan MarketChannelMessage, cfg.MessageBuffer)

	if err := c.sendInitialSubscribe(ctx); err != nil {
		c.closeLocked(ctx)
		return fmt.Errorf("initial subscribe: %w", err)
	}

	go c.readLoop(ctx)
	go c.pingLoop(ctx)

	return nil
}

// Messages exposes a channel that yields each incoming websocket payload.
func (c *MarketClient) Messages() <-chan MarketChannelMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.messages
}

// Subscribe sends a subscribe operation for the given tokens.
func (c *MarketClient) Subscribe(ctx context.Context, assetIDs []string) error {
	return c.sendOperation(ctx, "subscribe", assetIDs)
}

// Unsubscribe sends an unsubscribe operation for the given tokens.
func (c *MarketClient) Unsubscribe(ctx context.Context, assetIDs []string) error {
	return c.sendOperation(ctx, "unsubscribe", assetIDs)
}

// Close shuts down the websocket connection.
func (c *MarketClient) Close(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
	}
	return c.closeLocked(ctx)
}

func (c *MarketClient) sendInitialSubscribe(ctx context.Context) error {
	payload := map[string]any{
		"assets_ids": c.cfg.AssetIDs,
		"type":       "market",
	}
	if c.cfg.CustomFeatureEnabled {
		payload["custom_feature_enabled"] = true
	}
	return wsjson.Write(ctx, c.conn, payload)
}

func (c *MarketClient) sendOperation(ctx context.Context, operation string, assetIDs []string) error {
	if len(assetIDs) == 0 {
		return errors.New("asset IDs are required for operation")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return errors.New("connection is not initialized")
	}
	payload := map[string]any{
		"assets_ids": assetIDs,
		"operation":  operation,
	}
	if c.cfg.CustomFeatureEnabled {
		payload["custom_feature_enabled"] = true
	}
	return wsjson.Write(ctx, c.conn, payload)
}

func (c *MarketClient) readLoop(ctx context.Context) {
	defer func() {
		c.mu.Lock()
		if c.messages != nil {
			close(c.messages)
			c.messages = nil
		}
		c.mu.Unlock()
	}()

	for {
		_, msg, err := c.conn.Read(ctx)
		if err != nil {
			return
		}

		var meta struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(msg, &meta)

		payload := MarketChannelMessage{
			Raw:  append([]byte(nil), msg...), // copy for safety
			Type: meta.Type,
		}

		select {
		case c.messages <- payload:
		case <-ctx.Done():
			return
		}
	}
}

func (c *MarketClient) pingLoop(ctx context.Context) {
	ticker := time.NewTicker(c.cfg.PingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = c.conn.Ping(ctx)
		}
	}
}

func (c *MarketClient) closeLocked(ctx context.Context) error {
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close(websocket.StatusNormalClosure, "closing")
	c.conn = nil
	return err
}
