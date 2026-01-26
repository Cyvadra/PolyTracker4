package stream

import (
	"encoding/json"
	"strings"

	"ptracker/internal/leaderboard"
)

// ParseTradeEvent attempts to parse a per-user trade message from a market websocket payload.
//
// Polymarket market websocket schemas vary; this function is intentionally defensive and
// will return ok=false if required fields are not present.
func ParseTradeEvent(raw []byte) (ev leaderboard.TradeEvent, ok bool) {
	var msg any
	if err := json.Unmarshal(raw, &msg); err != nil {
		return leaderboard.TradeEvent{}, false
	}

	m, _ := msg.(map[string]any)
	if m == nil {
		return leaderboard.TradeEvent{}, false
	}

	// Some payloads wrap fields under "data" or "payload".
	if inner, ok2 := m["data"].(map[string]any); ok2 && inner != nil {
		m = inner
	} else if inner, ok2 := m["payload"].(map[string]any); ok2 && inner != nil {
		m = inner
	}

	typ := strings.ToLower(getString(m, "type", "event", "event_type"))
	if typ == "" {
		// Try root if not in inner
		typ = strings.ToLower(getString(msg.(map[string]any), "type", "event", "event_type"))
	}

	if typ != "" && typ != "trade" && typ != "match" && typ != "orders_matched" {
		return leaderboard.TradeEvent{}, false
	}

	wallet := getString(m,
		"proxyWallet", "proxy_wallet",
		"user", "user_address",
		"maker", "maker_address",
		"taker", "taker_address",
	)
	if wallet == "" {
		return leaderboard.TradeEvent{}, false
	}

	outcomeIdx := getInt(m, "outcomeIndex", "outcome_index")
	if outcomeIdx != 0 && outcomeIdx != 1 {
		return leaderboard.TradeEvent{}, false
	}

	sideStr := strings.ToUpper(getString(m, "side"))
	if sideStr == "" {
		return leaderboard.TradeEvent{}, false
	}
	side := leaderboard.Side(sideStr)
	if side != leaderboard.SideBuy && side != leaderboard.SideSell {
		return leaderboard.TradeEvent{}, false
	}

	size := getFloat(m, "size", "shares", "amount", "quantity")
	if size == 0 {
		return leaderboard.TradeEvent{}, false
	}
	price := getFloat(m, "price")
	ts := getInt64(m, "timestamp", "ts", "time")

	return leaderboard.TradeEvent{
		ProxyWallet:  wallet,
		OutcomeIndex: outcomeIdx,
		Side:         side,
		Size:         size,
		Price:        price,
		Timestamp:    ts,
	}, true
}

func getString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch t := v.(type) {
			case string:
				return strings.TrimSpace(t)
			}
		}
	}
	return ""
}

func getFloat(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch t := v.(type) {
			case float64:
				return t
			case float32:
				return float64(t)
			case int:
				return float64(t)
			case int64:
				return float64(t)
			case json.Number:
				if f, err := t.Float64(); err == nil {
					return f
				}
			case string:
				// Best-effort; json.Unmarshal into interface{} uses float64 typically,
				// but some payloads may keep it as string.
				if f, err := json.Number(t).Float64(); err == nil {
					return f
				}
			}
		}
	}
	return 0
}

func getInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch t := v.(type) {
			case float64:
				return int(t)
			case int:
				return t
			case int64:
				return int(t)
			case json.Number:
				if i, err := t.Int64(); err == nil {
					return int(i)
				}
			case string:
				if i, err := json.Number(t).Int64(); err == nil {
					return int(i)
				}
			}
		}
	}
	return 0
}

func getInt64(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch t := v.(type) {
			case float64:
				return int64(t)
			case int:
				return int64(t)
			case int64:
				return t
			case json.Number:
				if i, err := t.Int64(); err == nil {
					return i
				}
			case string:
				if i, err := json.Number(t).Int64(); err == nil {
					return i
				}
			}
		}
	}
	return 0
}
