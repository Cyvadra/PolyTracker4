package trading

import (
	"context"
	"fmt"
	"math"
	"strconv"

	"ptracker/internal/utils"

	polymarket_sdk "github.com/0xNetuser/Polymarket-golang/polymarket"
)

type Side string

const (
	Buy  Side = "BUY"
	Sell Side = "SELL"
)

type OrderType string

const (
	OrderTypeFOK OrderType = "FOK"
	OrderTypeFAK OrderType = "FAK"
	OrderTypeGTC OrderType = "GTC"
)

type PlaceOrderRequest struct {
	TokenID string
	Side    Side
	Price   float64
	Size    float64

	FeeRateBps int
}

type OrderResult struct {
	Success      bool
	OrderID      string
	FilledSize   float64
	AveragePrice float64
	Raw          *polymarket_sdk.PostOrderResult
}

func PlaceOrder(ctx context.Context, clob *polymarket_sdk.ClobClient, typ OrderType, req PlaceOrderRequest) (*OrderResult, error) {
	if clob == nil {
		return nil, fmt.Errorf("clob client is nil")
	}
	if req.TokenID == "" {
		return nil, fmt.Errorf("token id is required")
	}
	if req.Side != Buy && req.Side != Sell {
		return nil, fmt.Errorf("invalid side: %q", req.Side)
	}
	if math.IsNaN(req.Price) || math.IsInf(req.Price, 0) || req.Price <= 0 {
		return nil, fmt.Errorf("invalid price: %v", req.Price)
	}
	if req.Price < 0.01 {
		req.Price = 0.01
	}
	if req.Price > 0.99 {
		req.Price = 0.99
	}
	if math.IsNaN(req.Size) || math.IsInf(req.Size, 0) || req.Size <= 0 {
		return nil, fmt.Errorf("invalid size: %v", req.Size)
	}

	// Round price to 2 decimals and size to integer per Polymarket API requirements
	price := utils.RoundPrice(req.Price)
	var size float64
	if req.Side == Sell {
		size = utils.RoundSizeForSell(req.Size)
	} else {
		size = utils.RoundSize(req.Size)
	}

	// Ensure size is still valid after rounding
	if size <= 0 {
		return nil, fmt.Errorf("size too small after rounding: %v -> %v", req.Size, size)
	}

	orderArgs := &polymarket_sdk.OrderArgs{
		TokenID:    req.TokenID,
		Price:      price,
		Size:       size,
		Side:       string(req.Side),
		FeeRateBps: req.FeeRateBps,
		Nonce:      0, // auto
		Expiration: 0,
		Taker:      "",
	}

	signed, err := clob.CreateOrder(orderArgs, nil)
	if err != nil {
		return nil, fmt.Errorf("create order: %w", err)
	}

	var rawResult *polymarket_sdk.PostOrderResult
	switch typ {
	case OrderTypeFOK:
		rawResult, err = clob.PostOrder(signed, polymarket_sdk.OrderTypeFOK)
	case OrderTypeFAK:
		rawResult, err = clob.PostOrder(signed, polymarket_sdk.OrderTypeFAK)
	case OrderTypeGTC:
		rawResult, err = clob.PostOrder(signed, polymarket_sdk.OrderTypeGTC)
	default:
		return nil, fmt.Errorf("unsupported order type: %q", typ)
	}

	if err != nil {
		return nil, err
	}

	return &OrderResult{
		Success: rawResult != nil,
		Raw:     rawResult,
	}, nil
}

// OrderStatus represents the status of an order
type OrderStatus string

const (
	OrderStatusLive     OrderStatus = "LIVE"     // Order is active on the book
	OrderStatusMatched  OrderStatus = "MATCHED"  // Order fully filled
	OrderStatusCanceled OrderStatus = "CANCELED" // Order was canceled
	OrderStatusDelayed  OrderStatus = "DELAYED"  // Order is delayed
	OrderStatusUnknown  OrderStatus = "UNKNOWN"  // Unknown status
)

// QueryOrderResult contains the status and fill information of an order
type QueryOrderResult struct {
	OrderID       string
	Status        OrderStatus
	OriginalSize  float64 // Original order size
	SizeMatched   float64 // Amount filled
	Price         float64 // Order price
	Side          string  // BUY or SELL
	TokenID       string  // Asset token ID
	IsFilled      bool    // True if fully filled
	IsPartialFill bool    // True if partially filled
	IsLive        bool    // True if order is still active
}

// QueryOrder retrieves the current status of a GTC/GTD order by its ID.
// This is useful for checking if an order has been filled (partially or completely).
func QueryOrder(ctx context.Context, clob *polymarket_sdk.ClobClient, orderID string) (*QueryOrderResult, error) {
	if clob == nil {
		return nil, fmt.Errorf("clob client is nil")
	}
	if orderID == "" {
		return nil, fmt.Errorf("order id is required")
	}

	raw, err := clob.GetOrder(orderID)
	if err != nil {
		return nil, fmt.Errorf("get order %s: %w", orderID, err)
	}

	// The SDK returns interface{}, we need to type assert to map
	orderMap, ok := raw.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("unexpected response type for order %s: %T", orderID, raw)
	}

	result := &QueryOrderResult{
		OrderID: orderID,
		Status:  OrderStatusUnknown,
	}

	// Parse status
	if status, ok := orderMap["status"].(string); ok {
		result.Status = OrderStatus(status)
	}

	// Parse original size
	if origSize, ok := orderMap["original_size"].(string); ok {
		if v, err := strconv.ParseFloat(origSize, 64); err == nil {
			result.OriginalSize = v
		}
	}

	// Parse size matched (filled amount)
	if sizeMatched, ok := orderMap["size_matched"].(string); ok {
		if v, err := strconv.ParseFloat(sizeMatched, 64); err == nil {
			result.SizeMatched = v
		}
	}

	// Parse price
	if price, ok := orderMap["price"].(string); ok {
		if v, err := strconv.ParseFloat(price, 64); err == nil {
			result.Price = v
		}
	}

	// Parse side
	if side, ok := orderMap["side"].(string); ok {
		result.Side = side
	}

	// Parse asset (token ID)
	if asset, ok := orderMap["asset_id"].(string); ok {
		result.TokenID = asset
	}

	// Determine fill status
	result.IsFilled = result.Status == OrderStatusMatched
	result.IsLive = result.Status == OrderStatusLive
	result.IsPartialFill = result.SizeMatched > 0 && result.SizeMatched < result.OriginalSize

	return result, nil
}

// GetOrderIDFromResult extracts the order ID from a PlaceOrder result.
// For GTC/GTD orders, this ID can be used with QueryOrder to check fulfillment status.
func GetOrderIDFromResult(result *OrderResult) (string, error) {
	if result == nil || result.Raw == nil {
		return "", fmt.Errorf("nil result")
	}

	// The response from PostOrder is stored in Raw.Response
	resp := result.Raw.Response
	if resp == nil {
		return "", fmt.Errorf("nil response in result")
	}

	// Try to extract order ID from the response
	respMap, ok := resp.(map[string]interface{})
	if !ok {
		return "", fmt.Errorf("unexpected response type: %T", resp)
	}

	// Polymarket API typically returns "orderID" or "id" in the response
	if orderID, ok := respMap["orderID"].(string); ok && orderID != "" {
		return orderID, nil
	}
	if orderID, ok := respMap["id"].(string); ok && orderID != "" {
		return orderID, nil
	}

	return "", fmt.Errorf("order id not found in response")
}
