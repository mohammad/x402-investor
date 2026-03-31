package advisor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"x402-investor/internal/market"
)

const anthropicAPI = "https://api.anthropic.com/v1/messages"
const model = "claude-sonnet-4-6"

// RebalanceAction is a single swap instruction Phantom MCP can execute.
type RebalanceAction struct {
	Action string  `json:"action"` // "swap" | "hold"
	From   string  `json:"from"`
	To     string  `json:"to"`
	Amount float64 `json:"amount"`
	Reason string  `json:"reason"`
}

// Recommendation is the structured output returned to the MCP caller.
type Recommendation struct {
	Rationale string            `json:"rationale"`
	Actions   []RebalanceAction `json:"actions"`
	RiskNotes string            `json:"riskNotes"`
}

type SuggestInput struct {
	Portfolio   any                   `json:"portfolio"`
	RiskProfile string                `json:"riskProfile"`
	Market      *market.MarketContext `json:"market,omitempty"`
}

// Suggest calls the Claude API with an enriched prompt and returns a
// structured rebalancing recommendation.
func Suggest(ctx context.Context, apiKey string, input SuggestInput) (*Recommendation, error) {
	reqBody, err := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 1024,
		"messages": []map[string]string{
			{"role": "user", "content": buildPrompt(input)},
		},
	})
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, anthropicAPI, bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("x-api-key", apiKey)
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	httpReq.Header.Set("content-type", "application/json")

	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("claude API request failed: %w", err)
	}
	defer resp.Body.Close()

	var apiResp struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if apiResp.Error != nil {
		return nil, fmt.Errorf("claude API error: %s", apiResp.Error.Message)
	}
	if len(apiResp.Content) == 0 {
		return nil, fmt.Errorf("empty response from claude")
	}

	var rec Recommendation
	if err := json.Unmarshal([]byte(apiResp.Content[0].Text), &rec); err != nil {
		return nil, fmt.Errorf("parse recommendation JSON: %w\nraw: %s", err, apiResp.Content[0].Text)
	}
	return &rec, nil
}

// buildPrompt constructs the enriched prompt sent to Claude.
// Each section is included only when its data is available, so the prompt
// degrades gracefully when market fetches fail.
func buildPrompt(input SuggestInput) string {
	var b strings.Builder

	b.WriteString("You are a crypto portfolio advisor with access to live market data.\n\n")
	b.WriteString(fmt.Sprintf("RISK PROFILE: %s\n\n", strings.ToUpper(input.RiskProfile)))

	// ── Portfolio ──────────────────────────────────────────────────────────
	portfolioJSON, _ := json.MarshalIndent(input.Portfolio, "", "  ")
	b.WriteString("━━━ PORTFOLIO ━━━\n")
	b.WriteString(string(portfolioJSON))
	b.WriteString("\n")

	if totalUSD := totalPortfolioValue(input.Portfolio); totalUSD > 0 {
		b.WriteString(fmt.Sprintf("Total portfolio value: $%.2f\n", totalUSD))
	}
	b.WriteString("\n")

	// ── Asset prices & momentum ────────────────────────────────────────────
	if input.Market != nil && len(input.Market.Prices) > 0 {
		b.WriteString("━━━ ASSET PRICES & MOMENTUM ━━━\n")
		// Show prices for tokens present in the portfolio
		for sym, geckoID := range market.CoinGeckoID {
			price, ok := input.Market.Prices[geckoID]
			if !ok || price.USD == 0 {
				continue
			}
			// Deduplicate — only print each geckoID once
			if sym != geckoID && alreadyPrinted(&b, geckoID) {
				continue
			}
			b.WriteString(fmt.Sprintf("• %-8s $%-10.2f | 24h: %+.2f%% | 7d vol: %+.2f%% | mkt cap: $%.0fB\n",
				sym,
				price.USD,
				price.USD24hChange,
				price.USD7dVolChange,
				price.USDMarketCap/1e9,
			))
		}
		b.WriteString("\n")
	}

	// ── Market sentiment ───────────────────────────────────────────────────
	if input.Market != nil && input.Market.FearGreed != nil {
		fg := input.Market.FearGreed
		b.WriteString("━━━ MARKET SENTIMENT ━━━\n")
		b.WriteString(fmt.Sprintf("Fear & Greed Index: %d/100 — \"%s\" (as of %s)\n", fg.Value, fg.Label, fg.Timestamp))
		b.WriteString("  < 25: Extreme Fear (historically a buy signal)\n")
		b.WriteString("  25–45: Fear\n")
		b.WriteString("  45–55: Neutral\n")
		b.WriteString("  55–75: Greed\n")
		b.WriteString("  > 75: Extreme Greed (historically a caution/top signal)\n\n")
	}

	// ── Macro market context ───────────────────────────────────────────────
	if input.Market != nil && input.Market.GlobalMarket != nil {
		gm := input.Market.GlobalMarket
		b.WriteString("━━━ MACRO MARKET CONTEXT ━━━\n")
		b.WriteString(fmt.Sprintf("Total crypto market cap: $%.2fT\n", gm.TotalMarketCapUSD/1e12))
		b.WriteString(fmt.Sprintf("24h market cap change:   %+.2f%%\n", gm.MarketCapChange24hPct))
		b.WriteString(fmt.Sprintf("BTC dominance: %.1f%%  (rising = risk-off rotation to BTC)\n", gm.BTCDominancePct))
		b.WriteString(fmt.Sprintf("ETH dominance: %.1f%%\n\n", gm.ETHDominancePct))
	}

	// ── Chain TVL ──────────────────────────────────────────────────────────
	if input.Market != nil && len(input.Market.ChainTVLs) > 0 {
		b.WriteString("━━━ CHAIN TVL (DeFiLlama) ━━━\n")
		for _, c := range input.Market.ChainTVLs {
			b.WriteString(fmt.Sprintf("• %s: $%.2fB TVL\n", c.Name, c.TVL/1e9))
		}
		b.WriteString("\n")
	}

	// ── Data availability note ─────────────────────────────────────────────
	if input.Market == nil || (len(input.Market.Prices) == 0 && input.Market.GlobalMarket == nil) {
		b.WriteString("Note: live market data is unavailable — advising on balances only.\n\n")
	} else if len(input.Market.Errors) > 0 {
		b.WriteString(fmt.Sprintf("Note: some market data unavailable (%s).\n\n",
			strings.Join(input.Market.Errors, "; ")))
	}

	// ── Rebalancing rules & output spec ───────────────────────────────────
	b.WriteString("━━━ REBALANCING RULES ━━━\n")
	b.WriteString("- Conservative: >60% stablecoins, minimal volatility exposure\n")
	b.WriteString("- Moderate: balanced mix, some growth assets, stablecoin buffer\n")
	b.WriteString("- Aggressive: maximum growth exposure, minimal stablecoins\n\n")

	b.WriteString("Use the market context to inform your reasoning. Reference specific price ")
	b.WriteString("momentum, sentiment, BTC dominance trends, and TVL in your rationale.\n\n")

	b.WriteString("Return ONLY valid JSON matching this exact structure (no markdown, no text outside the JSON):\n")
	b.WriteString(`{
  "rationale": "brief explanation referencing market conditions",
  "actions": [
    {
      "action": "swap",
      "from": "TOKEN_SYMBOL",
      "to": "TOKEN_SYMBOL",
      "amount": 0.0,
      "reason": "why this specific swap given current market data"
    }
  ],
  "riskNotes": "key risks the user should be aware of"
}`)
	b.WriteString("\n\nIf the portfolio is already well-balanced, return an empty actions array with rationale explaining why.")

	return b.String()
}

// totalPortfolioValue sums usdValue fields across the portfolio map.
func totalPortfolioValue(portfolio any) float64 {
	b, err := json.Marshal(portfolio)
	if err != nil {
		return 0
	}
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil {
		return 0
	}

	var total float64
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
			if usd, ok := tok["usdValue"].(float64); ok {
				total += usd
			}
		}
	}
	return total
}

// alreadyPrinted is a simple guard to avoid printing the same CoinGecko ID
// twice (e.g. ETH and WETH both map to "ethereum").
// It searches the already-written buffer for the geckoID.
func alreadyPrinted(b *strings.Builder, geckoID string) bool {
	return strings.Contains(b.String(), geckoID)
}
