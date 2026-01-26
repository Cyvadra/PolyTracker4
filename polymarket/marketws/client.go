package marketws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	reconnectInterval   = 2 * time.Second
)

// Credentials holds keys that the websocket API can require.
type Credentials struct {
	APIKey     string
	Secret     string
	Passphrase string
}

// Config carries initialization arguments for a market websocket client.
type Config struct {
	// AssetIDs are the token IDs whose book updates should be delivered.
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

// MarketClient manages a websocket connection to the market channel with auto-reconnect.
type MarketClient struct {
	mu       sync.Mutex
	cfg      Config
	conn     *websocket.Conn
	messages chan MarketChannelMessage
	cancel   context.CancelFunc
}

// Init initializes the client and starts the background connection manager.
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
	if c.cancel != nil {
		c.mu.Unlock()
		return errors.New("market client already initialized")
	}

	c.cfg = cfg
	c.messages = make(chan MarketChannelMessage, cfg.MessageBuffer)

	// Create a cancelable context for the client's internal loops
	internalCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	c.mu.Unlock()

	// Start the background manager that handles reconnection
	go c.manager(internalCtx)

	return nil
}

// manager handles the lifecycle of the websocket connection.
func (c *MarketClient) manager(ctx context.Context) {
	defer func() {
		c.mu.Lock()
		if c.messages != nil {
			close(c.messages)
			c.messages = nil
		}
		c.mu.Unlock()
	}()

	for {
		err := c.runOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return // Context canceled, exit manager
			}
			slog.Warn("market websocket connection failed, retrying", "err", err, "assetIDs", c.cfg.AssetIDs)
			select {
			case <-ctx.Done():
				return
			case <-time.After(reconnectInterval):
				continue
			}
		}
		// If runOnce returns nil without ctx.Done, check if we should still be running
		select {
		case <-ctx.Done():
			return
		default:
			// Unexpected return from runOnce without error, retry just in case
			time.Sleep(reconnectInterval)
		}
	}
}

// runOnce attempts a single connection lifecycle.
func (c *MarketClient) runOnce(ctx context.Context) error {
	url := strings.TrimRight(c.cfg.WSURL, "/") + "/ws/market"
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.Close(websocket.StatusAbnormalClosure, "reconnecting")

	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		if c.conn == conn {
			c.conn = nil
		}
		c.mu.Unlock()
	}()

	if err := c.sendInitialSubscribe(ctx, conn); err != nil {
		return fmt.Errorf("initial subscribe: %w", err)
	}

	slog.Info("market websocket connected", "assetIDs", c.cfg.AssetIDs)

	errChan := make(chan error, 2)
	go func() { errChan <- c.readLoop(ctx, conn) }()
	go func() { errChan <- c.pingLoop(ctx, conn) }()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errChan:
		return err
	}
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
		c.cancel = nil
	}
	return nil
}

func (c *MarketClient) sendInitialSubscribe(ctx context.Context, conn *websocket.Conn) error {
	payload := map[string]any{
		"assets_ids": c.cfg.AssetIDs,
		"type":       "market",
	}
	if c.cfg.CustomFeatureEnabled {
		payload["custom_feature_enabled"] = true
	}
	return wsjson.Write(ctx, conn, payload)
}

func (c *MarketClient) sendOperation(ctx context.Context, operation string, assetIDs []string) error {
	if len(assetIDs) == 0 {
		return errors.New("asset IDs are required for operation")
	}
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()

	if conn == nil {
		return errors.New("connection is not established")
	}
	payload := map[string]any{
		"assets_ids": assetIDs,
		"operation":  operation,
	}
	if c.cfg.CustomFeatureEnabled {
		payload["custom_feature_enabled"] = true
	}
	return wsjson.Write(ctx, conn, payload)
}

func (c *MarketClient) readLoop(ctx context.Context, conn *websocket.Conn) error {
	for {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			return fmt.Errorf("read: %w", err)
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
			return ctx.Err()
		}
	}
}

func (c *MarketClient) pingLoop(ctx context.Context, conn *websocket.Conn) error {
	ticker := time.NewTicker(c.cfg.PingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := conn.Ping(ctx); err != nil {
				return fmt.Errorf("ping: %w", err)
			}
		}
	}
}
