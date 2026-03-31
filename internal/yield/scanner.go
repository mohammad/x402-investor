package yield

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// Opportunity is a single yield pool surfaced by the scanner.
type Opportunity struct {
	Chain        string   `json:"chain"`
	Protocol     string   `json:"protocol"`
	Symbol       string   `json:"symbol"`
	APY          float64  `json:"apy"`
	APYBase      float64  `json:"apyBase"`
	APYReward    float64  `json:"apyReward"`
	TVLUsd       float64  `json:"tvlUsd"`
	Exposure     string   `json:"exposure"` // "single" | "multi"
	RewardTokens []string `json:"rewardTokens,omitempty"`
	IL7d         *float64 `json:"il7d,omitempty"` // impermanent loss %, nil for single-asset
	PoolID       string   `json:"poolId"`
}

// targetChains are the networks we care about.
var targetChains = map[string]bool{
	"Base":     true,
	"Solana":   true,
	"Ethereum": true,
}

// knownSymbols is the fallback set when no portfolio is provided.
var knownSymbols = map[string]bool{
	"ETH": true, "WETH": true, "USDC": true, "USDT": true,
	"DAI": true, "BTC": true, "WBTC": true, "CBBTC": true,
	"SOL": true, "MSOL": true, "JITOSOL": true,
}

const (
	minTVL     = 1_000_000 // $1M — filters out illiquid/scam pools
	maxResults = 20
)

// Scan fetches yield opportunities from DeFiLlama filtered to tokens in the
// portfolio. If portfolio is nil, falls back to all known symbols.
func Scan(ctx context.Context, portfolio any) ([]Opportunity, error) {
	held := extractSymbols(portfolio)
	if len(held) == 0 {
		held = knownSymbols
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://yields.llama.fi/pools", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("DeFiLlama yields: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DeFiLlama yields: status %d", resp.StatusCode)
	}

	var raw struct {
		Data []struct {
			Pool         string   `json:"pool"`
			Chain        string   `json:"chain"`
			Project      string   `json:"project"`
			Symbol       string   `json:"symbol"`
			TVLUsd       float64  `json:"tvlUsd"`
			APY          float64  `json:"apy"`
			APYBase      float64  `json:"apyBase"`
			APYReward    float64  `json:"apyReward"`
			Exposure     string   `json:"exposure"`
			RewardTokens []string `json:"rewardTokens"`
			IL7d         *float64 `json:"il7d"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode yields: %w", err)
	}

	var results []Opportunity
	for _, p := range raw.Data {
		if !targetChains[p.Chain] {
			continue
		}
		if p.TVLUsd < minTVL {
			continue
		}
		if p.APY <= 0 {
			continue
		}
		if !matchesHeld(p.Symbol, held) {
			continue
		}
		results = append(results, Opportunity{
			Chain:        p.Chain,
			Protocol:     p.Project,
			Symbol:       p.Symbol,
			APY:          p.APY,
			APYBase:      p.APYBase,
			APYReward:    p.APYReward,
			TVLUsd:       p.TVLUsd,
			Exposure:     p.Exposure,
			RewardTokens: p.RewardTokens,
			IL7d:         p.IL7d,
			PoolID:       p.Pool,
		})
	}

	sort.Slice(results, func(i, j int) bool {
		return results[i].APY > results[j].APY
	})
	if len(results) > maxResults {
		results = results[:maxResults]
	}

	return results, nil
}

// matchesHeld returns true if any component of a pool symbol (e.g. "USDC-ETH")
// matches a token the user holds.
func matchesHeld(poolSymbol string, held map[string]bool) bool {
	for _, part := range strings.Split(poolSymbol, "-") {
		if held[strings.ToUpper(strings.TrimSpace(part))] {
			return true
		}
	}
	return false
}

// extractSymbols walks the portfolio JSON returned by get_portfolio and
// collects the set of token symbols (uppercased) the user holds.
func extractSymbols(portfolio any) map[string]bool {
	if portfolio == nil {
		return nil
	}
	b, err := json.Marshal(portfolio)
	if err != nil {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil {
		return nil
	}
	symbols := map[string]bool{}
	for _, key := range []string{"base", "solana"} {
		chain, ok := root[key].(map[string]any)
		if !ok {
			continue
		}
		tokens, ok := chain["tokens"].(map[string]any)
		if !ok {
			continue
		}
		for _, v := range tokens {
			tok, ok := v.(map[string]any)
			if !ok {
				continue
			}
			if sym, ok := tok["symbol"].(string); ok && sym != "" {
				symbols[strings.ToUpper(strings.TrimSpace(sym))] = true
			}
		}
	}
	return symbols
}
