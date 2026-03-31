package market

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// CoinGeckoID maps a token symbol to its CoinGecko price ID.
var CoinGeckoID = map[string]string{
	"ETH":     "ethereum",
	"WETH":    "ethereum",
	"BTC":     "bitcoin",
	"WBTC":    "bitcoin",
	"cbBTC":   "bitcoin",
	"USDC":    "usd-coin",
	"USDT":    "tether",
	"DAI":     "dai",
	"SOL":     "solana",
	"mSOL":    "msol",
	"jitoSOL": "jito-staked-sol",
}

const coinGeckoIDs = "ethereum,bitcoin,solana,usd-coin,dai,tether,msol,jito-staked-sol"

// ── Types ────────────────────────────────────────────────────────────────────

type TokenPrice struct {
	USD            float64 `json:"usd"`
	USD24hChange   float64 `json:"usd_24h_change"`
	USD7dVolChange float64 `json:"usd_7d_vol_change"`
	USDMarketCap   float64 `json:"usd_market_cap"`
}

type GlobalMarket struct {
	TotalMarketCapUSD     float64 `json:"totalMarketCapUSD"`
	MarketCapChange24hPct float64 `json:"marketCapChange24hPct"`
	BTCDominancePct       float64 `json:"btcDominancePct"`
	ETHDominancePct       float64 `json:"ethDominancePct"`
}

type FearGreed struct {
	Value     int    `json:"value"`
	Label     string `json:"label"`
	Timestamp string `json:"timestamp"`
}

type ChainTVL struct {
	Name string  `json:"name"`
	TVL  float64 `json:"tvl"`
}

// MarketContext is the complete enrichment payload passed to the advisor.
// Individual fields are nil/empty when their fetch fails — the advisor
// degrades gracefully rather than blocking on partial data.
type MarketContext struct {
	FetchedAt    time.Time             `json:"fetchedAt"`
	Prices       map[string]TokenPrice `json:"prices"`
	GlobalMarket *GlobalMarket         `json:"globalMarket"`
	FearGreed    *FearGreed            `json:"fearGreed"`
	ChainTVLs    []ChainTVL            `json:"chainTVLs"`
	Errors       []string              `json:"errors,omitempty"`
}

// ── FetchContext ─────────────────────────────────────────────────────────────

type fetchResult struct {
	field string
	data  any
	err   error
}

// FetchContext concurrently fetches token prices, global market data, the
// Fear & Greed index, and chain TVLs. It always returns a non-nil
// *MarketContext; failures are recorded in MarketContext.Errors.
func FetchContext(parent context.Context) *MarketContext {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()

	ch := make(chan fetchResult, 4)

	go func() {
		prices, err := fetchPrices(ctx)
		ch <- fetchResult{"prices", prices, err}
	}()
	go func() {
		global, err := fetchGlobal(ctx)
		ch <- fetchResult{"global", global, err}
	}()
	go func() {
		fg, err := fetchFearGreed(ctx)
		ch <- fetchResult{"feargreed", fg, err}
	}()
	go func() {
		tvls, err := fetchChainTVLs(ctx)
		ch <- fetchResult{"tvls", tvls, err}
	}()

	mc := &MarketContext{
		FetchedAt: time.Now().UTC(),
		Prices:    make(map[string]TokenPrice),
	}

	for range 4 {
		r := <-ch
		if r.err != nil {
			mc.Errors = append(mc.Errors, fmt.Sprintf("%s: %v", r.field, r.err))
			continue
		}
		switch r.field {
		case "prices":
			mc.Prices = r.data.(map[string]TokenPrice)
		case "global":
			mc.GlobalMarket = r.data.(*GlobalMarket)
		case "feargreed":
			mc.FearGreed = r.data.(*FearGreed)
		case "tvls":
			mc.ChainTVLs = r.data.([]ChainTVL)
		}
	}

	return mc
}

// ── Individual fetchers ───────────────────────────────────────────────────────

func fetchPrices(ctx context.Context) (map[string]TokenPrice, error) {
	url := "https://api.coingecko.com/api/v3/simple/price?ids=" + coinGeckoIDs +
		"&vs_currencies=usd&include_24hr_change=true&include_7d_vol_change=true&include_market_cap=true"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("CoinGecko prices: status %d", resp.StatusCode)
	}

	var result map[string]TokenPrice
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	return result, nil
}

func fetchGlobal(ctx context.Context) (*GlobalMarket, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.coingecko.com/api/v3/global", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("CoinGecko global: status %d", resp.StatusCode)
	}

	var raw struct {
		Data struct {
			TotalMarketCap              map[string]float64 `json:"total_market_cap"`
			MarketCapChangePercentage24h float64           `json:"market_cap_change_percentage_24h_usd"`
			MarketCapPercentage          map[string]float64 `json:"market_cap_percentage"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}

	return &GlobalMarket{
		TotalMarketCapUSD:     raw.Data.TotalMarketCap["usd"],
		MarketCapChange24hPct: raw.Data.MarketCapChangePercentage24h,
		BTCDominancePct:       raw.Data.MarketCapPercentage["btc"],
		ETHDominancePct:       raw.Data.MarketCapPercentage["eth"],
	}, nil
}

func fetchFearGreed(ctx context.Context) (*FearGreed, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.alternative.me/fng/", nil)
	if err != nil {
		return nil, err
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fear & greed: status %d", resp.StatusCode)
	}

	var raw struct {
		Data []struct {
			Value               string `json:"value"`
			ValueClassification string `json:"value_classification"`
			Timestamp           string `json:"timestamp"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	if len(raw.Data) == 0 {
		return nil, fmt.Errorf("fear & greed: empty response")
	}

	val, err := strconv.Atoi(raw.Data[0].Value)
	if err != nil {
		return nil, fmt.Errorf("fear & greed: parse value: %w", err)
	}

	ts := raw.Data[0].Timestamp
	unixSec, err := strconv.ParseInt(ts, 10, 64)
	date := ts
	if err == nil {
		date = time.Unix(unixSec, 0).UTC().Format("2006-01-02")
	}

	return &FearGreed{
		Value:     val,
		Label:     raw.Data[0].ValueClassification,
		Timestamp: date,
	}, nil
}

func fetchChainTVLs(ctx context.Context) ([]ChainTVL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.llama.fi/v2/chains", nil)
	if err != nil {
		return nil, err
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DeFiLlama: status %d", resp.StatusCode)
	}

	var chains []struct {
		Name string  `json:"name"`
		TVL  float64 `json:"tvl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&chains); err != nil {
		return nil, err
	}

	var result []ChainTVL
	targets := map[string]bool{"Base": true, "Solana": true}
	for _, c := range chains {
		if targets[c.Name] {
			result = append(result, ChainTVL{Name: c.Name, TVL: c.TVL})
		}
	}
	return result, nil
}

// ── PopulateUSDValues ─────────────────────────────────────────────────────────

// PopulateUSDValues walks the portfolio (which arrives as any from the MCP
// handler) and fills in "usdValue" for each token using mc.Prices.
// Uses a JSON round-trip to stay decoupled from the chain package types.
func PopulateUSDValues(portfolio any, mc *MarketContext) any {
	if mc == nil || len(mc.Prices) == 0 {
		return portfolio
	}

	b, err := json.Marshal(portfolio)
	if err != nil {
		return portfolio
	}

	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil {
		return portfolio
	}

	// Walk both "base" and "solana" sub-objects, plus the root itself
	// (handles single-chain portfolios passed directly).
	for _, key := range []string{"base", "solana", ""} {
		var node map[string]any
		if key == "" {
			node = root
		} else {
			sub, ok := root[key]
			if !ok {
				continue
			}
			node, ok = sub.(map[string]any)
			if !ok {
				continue
			}
		}

		tokens, ok := node["tokens"].(map[string]any)
		if !ok {
			continue
		}

		for _, v := range tokens {
			tok, ok := v.(map[string]any)
			if !ok {
				continue
			}
			sym, _ := tok["symbol"].(string)
			sym = strings.TrimSpace(sym)
			geckoID, found := CoinGeckoID[sym]
			if !found {
				continue
			}
			price, found := mc.Prices[geckoID]
			if !found {
				continue
			}
			bal, _ := tok["balance"].(float64)
			tok["usdValue"] = bal * price.USD
		}
	}

	// Return the enriched structure as any via a JSON round-trip.
	enriched, err := json.Marshal(root)
	if err != nil {
		return portfolio
	}
	var out any
	if err := json.Unmarshal(enriched, &out); err != nil {
		return portfolio
	}
	return out
}
