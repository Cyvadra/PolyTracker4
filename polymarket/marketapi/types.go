package marketapi

import (
	"encoding/json"
	"fmt"
	"strconv"
)

type Market struct {
	Slug          string
	Question      string
	ConditionID   string
	Outcomes      []string
	ClobTokenIDs  []string
	OutcomePrices []float64
}

type Holder struct {
	ProxyWallet string
	Name        string
	Pseudonym   string
	Outcome     int
	Shares      float64
}

type LeaderboardAllTime struct {
	ProxyWallet string
	UserName    string
	Rank        string
	VolumeUSD   float64
	PnLUSD      float64
}

type PnLPoint struct {
	T int64   `json:"t"`
	P float64 `json:"p"`
}

type marketBySlugResponse struct {
	Slug          string          `json:"slug"`
	Question      string          `json:"question"`
	ConditionID   string          `json:"conditionId"`
	Outcomes      json.RawMessage `json:"outcomes"`
	ClobTokenIDs  json.RawMessage `json:"clobTokenIds"`
	OutcomePrices json.RawMessage `json:"outcomePrices"`
}

type holdersResponse struct {
	Token   string           `json:"token"`
	Holders []holderResponse `json:"holders"`
}

type holderResponse struct {
	ProxyWallet  string  `json:"proxyWallet"`
	Name         string  `json:"name"`
	Pseudonym    string  `json:"pseudonym"`
	OutcomeIndex int     `json:"outcomeIndex"`
	Amount       float64 `json:"amount"`
}

type leaderboardResponse struct {
	Rank        string  `json:"rank"`
	ProxyWallet string  `json:"proxyWallet"`
	UserName    string  `json:"userName"`
	Vol         float64 `json:"vol"`
	PnL         float64 `json:"pnl"`
}

type pnlPointResponse struct {
	T int64   `json:"t"`
	P float64 `json:"p"`
}

func parseOutcomes(raw json.RawMessage) ([]string, error) {
	return parseStringifiedStringArray(raw, "outcomes")
}

func parseClobTokenIDs(raw json.RawMessage) ([]string, error) {
	return parseStringifiedStringArray(raw, "clobTokenIds")
}

func parseOutcomePrices(raw json.RawMessage) ([]float64, error) {
	return parseStringifiedFloatArray(raw, "outcomePrices")
}

func parseStringifiedStringArray(raw json.RawMessage, field string) ([]string, error) {
	// gamma-api sometimes returns fields like outcomes/clobTokenIds as a JSON string containing a JSON array.
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil && asString != "" {
		var arr []string
		if err := json.Unmarshal([]byte(asString), &arr); err != nil {
			return nil, err
		}
		return arr, nil
	}

	// Otherwise, attempt direct array.
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil && len(arr) > 0 {
		return arr, nil
	}
	return nil, fmt.Errorf("unsupported %s payload: %s", field, string(raw))
}

func parseStringifiedFloatArray(raw json.RawMessage, field string) ([]float64, error) {
	// gamma-api sometimes returns fields like outcomePrices as a JSON string containing a JSON array.
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil && asString != "" {
		// Prefer []string because sample is like ["0.495","0.505"].
		var arrStr []string
		if err := json.Unmarshal([]byte(asString), &arrStr); err == nil && len(arrStr) > 0 {
			arr := make([]float64, 0, len(arrStr))
			for _, s := range arrStr {
				f, err := strconv.ParseFloat(s, 64)
				if err != nil {
					return nil, err
				}
				arr = append(arr, f)
			}
			return arr, nil
		}
		var arr []float64
		if err := json.Unmarshal([]byte(asString), &arr); err == nil && len(arr) > 0 {
			return arr, nil
		}
		return nil, fmt.Errorf("unsupported %s payload: %s", field, asString)
	}

	// Otherwise, attempt direct array of numbers.
	var arr []float64
	if err := json.Unmarshal(raw, &arr); err == nil && len(arr) > 0 {
		return arr, nil
	}

	// Or direct array of strings.
	var arrStr []string
	if err := json.Unmarshal(raw, &arrStr); err == nil && len(arrStr) > 0 {
		arr = make([]float64, 0, len(arrStr))
		for _, s := range arrStr {
			sf, err2 := strconv.ParseFloat(s, 64)
			if err2 != nil {
				return nil, err2
			}
			arr = append(arr, sf)
		}
		return arr, nil
	}

	return nil, fmt.Errorf("unsupported %s payload: %s", field, string(raw))
}

func UniqueWalletsFromHolders(byOutcome map[int][]Holder) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, 256)
	for _, hs := range byOutcome {
		for _, h := range hs {
			if h.ProxyWallet == "" {
				continue
			}
			if _, ok := seen[h.ProxyWallet]; ok {
				continue
			}
			seen[h.ProxyWallet] = struct{}{}
			out = append(out, h.ProxyWallet)
		}
	}
	return out
}
