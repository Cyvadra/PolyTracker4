package leaderboard

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"

	"ptracker/polymarket/marketapi"
)

type Side string

const (
	SideBuy  Side = "BUY"
	SideSell Side = "SELL"
)

type TradeEvent struct {
	ProxyWallet  string
	OutcomeIndex int
	Side         Side
	Size         float64 // shares
	Price        float64
	Timestamp    int64
}

type Holder struct {
	ProxyWallet string
	Name        string
	Pseudonym   string
	Shares      float64
}

type State struct {
	mu sync.RWMutex

	byOutcome map[int]map[string]*Holder // outcomeIdx -> wallet -> holder

	baselineHash string
}

func NewState() *State {
	return &State{
		byOutcome: map[int]map[string]*Holder{
			0: {},
			1: {},
		},
	}
}

func (s *State) BaselineHash() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.baselineHash
}

// ResetFromTopHolders replaces state with a fresh TopHolders snapshot.
// It returns the new canonical hash fingerprint for change detection.
func (s *State) ResetFromTopHolders(byOutcome map[int][]marketapi.Holder) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.byOutcome = map[int]map[string]*Holder{
		0: {},
		1: {},
	}

	for outcomeIdx, holders := range byOutcome {
		if _, ok := s.byOutcome[outcomeIdx]; !ok {
			s.byOutcome[outcomeIdx] = map[string]*Holder{}
		}
		for _, h := range holders {
			if strings.TrimSpace(h.ProxyWallet) == "" {
				continue
			}
			s.byOutcome[outcomeIdx][h.ProxyWallet] = &Holder{
				ProxyWallet: h.ProxyWallet,
				Name:        h.Name,
				Pseudonym:   h.Pseudonym,
				Shares:      h.Shares,
			}
		}
	}

	s.baselineHash = fingerprintLocked(s.byOutcome)
	return s.baselineHash
}

func (s *State) ApplyTrade(ev TradeEvent) bool {
	if ev.ProxyWallet == "" || ev.Size == 0 {
		return false
	}
	if ev.OutcomeIndex != 0 && ev.OutcomeIndex != 1 {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	m := s.byOutcome[ev.OutcomeIndex]
	h := m[ev.ProxyWallet]
	if h == nil {
		h = &Holder{ProxyWallet: ev.ProxyWallet}
		m[ev.ProxyWallet] = h
	}

	switch ev.Side {
	case SideBuy:
		h.Shares += ev.Size
	case SideSell:
		h.Shares -= ev.Size
		if h.Shares < 0 {
			h.Shares = 0
		}
	default:
		return false
	}

	return true
}

func (s *State) WalletsUnion() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := map[string]struct{}{}
	out := make([]string, 0, 256)
	for _, m := range s.byOutcome {
		for w := range m {
			if _, ok := seen[w]; ok {
				continue
			}
			seen[w] = struct{}{}
			out = append(out, w)
		}
	}
	return out
}

func (s *State) TopN(outcomeIdx int, n int) []Holder {
	s.mu.RLock()
	defer s.mu.RUnlock()

	m := s.byOutcome[outcomeIdx]
	if len(m) == 0 || n <= 0 {
		return nil
	}
	all := make([]Holder, 0, len(m))
	for _, h := range m {
		all = append(all, *h)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Shares > all[j].Shares })
	if n > len(all) {
		n = len(all)
	}
	return all[:n]
}

func (s *State) All(outcomeIdx int) []Holder {
	s.mu.RLock()
	defer s.mu.RUnlock()

	m := s.byOutcome[outcomeIdx]
	if len(m) == 0 {
		return nil
	}
	all := make([]Holder, 0, len(m))
	for _, h := range m {
		all = append(all, *h)
	}
	return all
}

func (s *State) TotalShares(outcomeIdx int) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	total := 0.0
	for _, h := range s.byOutcome[outcomeIdx] {
		total += h.Shares
	}
	return total
}

func fingerprintLocked(byOutcome map[int]map[string]*Holder) string {
	// Canonical representation:
	// outcome=0|wallet|shares\n
	// outcome=1|wallet|shares\n
	rows := make([]string, 0, 1024)
	for outcomeIdx, m := range byOutcome {
		for wallet, h := range m {
			rows = append(rows, fmt.Sprintf("%d|%s|%.8f", outcomeIdx, wallet, h.Shares))
		}
	}
	sort.Strings(rows)
	sum := sha256.Sum256([]byte(strings.Join(rows, "\n")))
	return hex.EncodeToString(sum[:])
}

