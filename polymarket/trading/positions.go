package trading

import (
	"context"
	"fmt"
	"strings"

	"ptracker/polymarket/marketapi"
)

// PositionInfo represents an open position for a specific slug
type PositionInfo struct {
	Slug         string
	TokenID      string  // The asset token ID
	OutcomeIndex int     // 0 = Up/Yes, 1 = Down/No
	Outcome      string  // "Yes" or "No" / "Up" or "Down"
	Size         float64 // Number of shares
	AvgPrice     float64 // Average entry price
	CurrentPrice float64 // Current market price
	PnL          float64 // Unrealized PnL
}

// PositionManager handles querying and managing positions
type PositionManager struct {
	api          *marketapi.Client
	walletAddr   string
	cachedBySlug map[string][]PositionInfo // slug -> positions
}

// NewPositionManager creates a new position manager
func NewPositionManager(api *marketapi.Client, walletAddr string) *PositionManager {
	return &PositionManager{
		api:          api,
		walletAddr:   walletAddr,
		cachedBySlug: make(map[string][]PositionInfo),
	}
}

// FetchPositionsBySlug fetches all open positions for a specific market slug
func (pm *PositionManager) FetchPositionsBySlug(ctx context.Context, slug string) ([]PositionInfo, error) {
	if pm.api == nil {
		return nil, fmt.Errorf("api client is nil")
	}
	if pm.walletAddr == "" {
		return nil, fmt.Errorf("wallet address is required")
	}

	// Fetch all positions from the API (with reasonable limit)
	positions, err := pm.api.FetchPositions(ctx, pm.walletAddr, 500, 0)
	if err != nil {
		return nil, fmt.Errorf("fetch positions: %w", err)
	}

	// Filter positions for the specific slug
	var result []PositionInfo
	for _, p := range positions {
		// Match by slug or eventSlug
		if !matchesSlug(p, slug) {
			continue
		}

		// Only include positions with meaningful size
		if p.Size < 0.01 {
			continue
		}

		result = append(result, PositionInfo{
			Slug:         p.Slug,
			TokenID:      p.Asset,
			OutcomeIndex: p.OutcomeIndex,
			Outcome:      p.Outcome,
			Size:         p.Size,
			AvgPrice:     p.AvgPrice,
			CurrentPrice: p.CurrentPrice,
			PnL:          p.CashPnL,
		})
	}

	// Update cache
	pm.cachedBySlug[slug] = result

	return result, nil
}

// GetPositionForToken fetches position for a specific token ID
func (pm *PositionManager) GetPositionForToken(ctx context.Context, slug, tokenID string) (*PositionInfo, error) {
	positions, err := pm.FetchPositionsBySlug(ctx, slug)
	if err != nil {
		return nil, err
	}

	for _, p := range positions {
		if p.TokenID == tokenID {
			return &p, nil
		}
	}

	return nil, nil // No position found
}

// GetCachedPositions returns cached positions for a slug without API call
func (pm *PositionManager) GetCachedPositions(slug string) []PositionInfo {
	if positions, ok := pm.cachedBySlug[slug]; ok {
		result := make([]PositionInfo, len(positions))
		copy(result, positions)
		return result
	}
	return nil
}

// ClearCache clears the position cache for a slug
func (pm *PositionManager) ClearCache(slug string) {
	delete(pm.cachedBySlug, slug)
}

// MarkPositionClosed removes a position from the cache (for handling FOK errors)
func (pm *PositionManager) MarkPositionClosed(slug, tokenID string) {
	if positions, ok := pm.cachedBySlug[slug]; ok {
		var newPositions []PositionInfo
		for _, p := range positions {
			if p.TokenID != tokenID {
				newPositions = append(newPositions, p)
			}
		}
		pm.cachedBySlug[slug] = newPositions
	}
}

// TotalSize returns the total size for a token ID in the cache
func (pm *PositionManager) TotalSizeForToken(slug, tokenID string) float64 {
	positions := pm.GetCachedPositions(slug)
	var total float64
	for _, p := range positions {
		if p.TokenID == tokenID {
			total += p.Size
		}
	}
	return total
}

// matchesSlug checks if a position matches the given slug
func matchesSlug(p marketapi.Position, slug string) bool {
	// Exact match on slug
	if p.Slug == slug {
		return true
	}
	// Match on eventSlug
	if p.EventSlug == slug {
		return true
	}
	// Case-insensitive match
	if strings.EqualFold(p.Slug, slug) || strings.EqualFold(p.EventSlug, slug) {
		return true
	}
	return false
}
