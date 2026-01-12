package trading

import (
	"context"
	"fmt"
	"math"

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
