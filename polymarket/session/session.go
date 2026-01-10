package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/0xNetuser/Polymarket-golang/polymarket"
	"github.com/joho/godotenv"

	"ptracker/marketws"
)

const defaultEnvPath = ".env"

// Options control how the session loads environment values.
type Options struct {
	EnvPath string
}

// Account holds everything needed to trade and stream markets.
type Account struct {
	ClobClient    *polymarket.ClobClient
	ApiCreds      *polymarket.ApiCreds
	MarketCreds   marketws.Credentials
	WalletAddress string
	ChainID       int
	CLOBHost      string
	SignatureType *int
	Funder        string
	CustomFeature string
}

// NewAccount loads the env file, creates a CLOB client, derives/validates
// API credentials, and returns the assembled account.
func NewAccount(ctx context.Context, opts Options) (*Account, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	envPath := opts.EnvPath
	if envPath == "" {
		envPath = defaultEnvPath
	}
	if err := godotenv.Load(envPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("load env %q: %w", envPath, err)
	}

	clobHost := getenvDefault("CLOB_HOST", "https://clob.polymarket.com")
	chainID := getenvIntDefault("CHAIN_ID", 137)
	walletAddr := strings.TrimSpace(os.Getenv("WALLET_ADDRESS"))

	privateKey := strings.TrimSpace(os.Getenv("PRIVATE_KEY"))
	if privateKey == "" {
		return nil, fmt.Errorf("PRIVATE_KEY required")
	}

	var sigType *int
	if v := strings.TrimSpace(os.Getenv("SIGNATURE_TYPE")); v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("invalid SIGNATURE_TYPE %q: %w", v, err)
		}
		sigType = &parsed
	}

	funder := strings.TrimSpace(os.Getenv("FUNDER"))

	var creds *polymarket.ApiCreds
	apiKey := strings.TrimSpace(os.Getenv("CLOB_API_KEY"))
	apiSecret := strings.TrimSpace(os.Getenv("CLOB_SECRET"))
	apiPassphrase := strings.TrimSpace(os.Getenv("CLOB_PASSPHRASE"))
	if apiKey != "" || apiSecret != "" || apiPassphrase != "" {
		if apiKey == "" || apiSecret == "" || apiPassphrase == "" {
			return nil, fmt.Errorf("CLOB_API_KEY, CLOB_SECRET, CLOB_PASSPHRASE must all be set")
		}
		creds = &polymarket.ApiCreds{
			APIKey:        apiKey,
			APISecret:     apiSecret,
			APIPassphrase: apiPassphrase,
		}
	}

	client, err := polymarket.NewClobClient(clobHost, chainID, privateKey, creds, sigType, funder)
	if err != nil {
		return nil, fmt.Errorf("create clob client: %w", err)
	}

	if creds == nil {
		derived, err := client.CreateOrDeriveAPIKey(nil)
		if err != nil {
			return nil, fmt.Errorf("derive api key: %w", err)
		}
		creds = derived
	}

	marketCreds := marketws.Credentials{
		APIKey:     creds.APIKey,
		Secret:     creds.APISecret,
		Passphrase: creds.APIPassphrase,
	}

	return &Account{
		ClobClient:    client,
		ApiCreds:      creds,
		MarketCreds:   marketCreds,
		WalletAddress: walletAddr,
		ChainID:       chainID,
		CLOBHost:      clobHost,
		SignatureType: sigType,
		Funder:        funder,
	}, nil
}

func getenvDefault(key, def string) string {
	if v := os.Getenv(key); strings.TrimSpace(v) != "" {
		return v
	}
	return def
}

func getenvIntDefault(key string, def int) int {
	s := strings.TrimSpace(os.Getenv(key))
	if s == "" {
		return def
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return v
}
