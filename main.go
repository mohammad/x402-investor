package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"time"

	x402 "github.com/coinbase/x402/go"
	x402http "github.com/coinbase/x402/go/http"
	mcp402 "github.com/coinbase/x402/go/mcp"
	evmserver "github.com/coinbase/x402/go/mechanisms/evm/exact/server"
	"github.com/coinbase/x402/go/types"
	"github.com/joho/godotenv"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"x402-investor/internal/advisor"
	"x402-investor/internal/chain"
	"x402-investor/internal/market"
	"x402-investor/internal/yield"
)

func main() {
	_ = godotenv.Load()

	baseRPC        := envOr("BASE_RPC_URL", "https://mainnet.base.org")
	solanaRPC      := envOr("SOLANA_RPC_URL", "https://api.mainnet-beta.solana.com")
	anthropicKey   := os.Getenv("ANTHROPIC_API_KEY")
	payeeAddress   := os.Getenv("PAYEE_ADDRESS")
	facilitatorURL := envOr("FACILITATOR_URL", "https://x402.org/facilitator")

	server := buildServer(baseRPC, solanaRPC, anthropicKey, payeeAddress, facilitatorURL)

	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}

// buildServer constructs and returns the MCP server with all tools registered.
// Extracted so tests can call it without starting the stdio transport.
func buildServer(baseRPC, solanaRPC, anthropicKey, payeeAddress, facilitatorURL string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "x402-investor",
		Version: "0.1.0",
	}, nil)

	// ── get_portfolio (free) ──────────────────────────────────────────────────

	type PortfolioInput struct {
		EVMAddress    string `json:"evmAddress"    jsonschema:"EVM/Base wallet address (0x…)"`
		SolanaAddress string `json:"solanaAddress" jsonschema:"Solana wallet address (base58)"`
	}

	mcp.AddTool(server,
		&mcp.Tool{
			Name: "get_portfolio",
			Description: "Fetches real-time token balances for a wallet across Base (EVM) and/or Solana. " +
				"Returns live on-chain holdings for the advisor to reason over. " +
				"Provide at least one address.",
		},
		func(ctx context.Context, req *mcp.CallToolRequest, input PortfolioInput) (*mcp.CallToolResult, any, error) {
			if input.EVMAddress == "" && input.SolanaAddress == "" {
				return errorResult("provide at least one of evmAddress or solanaAddress"), nil, nil
			}

			type portfolioResult struct {
				FetchedAt string `json:"fetchedAt"`
				Base      any    `json:"base,omitempty"`
				Solana    any    `json:"solana,omitempty"`
			}
			result := portfolioResult{FetchedAt: time.Now().UTC().Format(time.RFC3339)}

			type chainResult struct {
				name string
				data any
				err  error
			}
			ch := make(chan chainResult, 2)

			if input.EVMAddress != "" {
				go func() {
					p, err := chain.GetBasePortfolio(ctx, baseRPC, input.EVMAddress)
					ch <- chainResult{"base", p, err}
				}()
			}
			if input.SolanaAddress != "" {
				go func() {
					p, err := chain.GetSolanaPortfolio(ctx, solanaRPC, input.SolanaAddress)
					ch <- chainResult{"solana", p, err}
				}()
			}

			count := 0
			if input.EVMAddress != "" {
				count++
			}
			if input.SolanaAddress != "" {
				count++
			}
			for range count {
				r := <-ch
				if r.err != nil {
					return errorResult(fmt.Sprintf("%s: %v", r.name, r.err)), nil, nil
				}
				if r.name == "base" {
					result.Base = r.data
				} else {
					result.Solana = r.data
				}
			}

			return jsonResult(result), nil, nil
		},
	)

	// ── suggest_rebalance ─────────────────────────────────────────────────────

	type RebalanceInput struct {
		Portfolio   any    `json:"portfolio"    jsonschema:"Output from get_portfolio"`
		RiskProfile string `json:"riskProfile"  jsonschema:"conservative | moderate | aggressive"`
	}

	// Core handler — x402 wrapper calls this only after payment is verified.
	rebalanceCore := func(ctx context.Context, req *mcp.CallToolRequest, input RebalanceInput) (*mcp.CallToolResult, any, error) {
		if anthropicKey == "" {
			return errorResult("ANTHROPIC_API_KEY not set"), nil, nil
		}

		// Fetch live market data concurrently (15s timeout, partial failures OK).
		mc := market.FetchContext(ctx)

		// Populate USD values in the portfolio using fetched prices.
		enrichedPortfolio := market.PopulateUSDValues(input.Portfolio, mc)

		rec, err := advisor.Suggest(ctx, anthropicKey, advisor.SuggestInput{
			Portfolio:   enrichedPortfolio,
			RiskProfile: input.RiskProfile,
			Market:      mc,
		})
		if err != nil {
			return errorResult("advisor error: " + err.Error()), nil, nil
		}
		return jsonResult(rec), nil, nil
	}

	if payeeAddress != "" {
		// ── Paid mode: gate with x402 ─────────────────────────────────────────
		resourceServer := x402.Newx402ResourceServer(
			x402.WithSchemeServer("eip155:8453", evmserver.NewExactEvmScheme()),
			x402.WithFacilitatorClient(x402http.NewHTTPFacilitatorClient(&x402http.FacilitatorConfig{
				URL: facilitatorURL,
			})),
		)

		// $0.01 USDC on Base mainnet — 6 decimals, so "10000" = $0.01
		wrapper := mcp402.NewPaymentWrapper(resourceServer, mcp402.PaymentWrapperConfig{
			Accepts: []types.PaymentRequirements{{
				Scheme:            "exact",
				Network:           "eip155:8453",
				Asset:             "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913",
				Amount:            "10000",
				PayTo:             payeeAddress,
				MaxTimeoutSeconds: 300,
			}},
			Resource: &types.ResourceInfo{
				URL:         "mcp://x402-investor/suggest_rebalance",
				Description: "AI portfolio rebalancing recommendations",
				MimeType:    "application/json",
			},
		})

		// x402 wrapper requires an untyped ToolHandler — bridge from typed core.
		untypedCore := mcp.ToolHandler(func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var input RebalanceInput
			if err := json.Unmarshal(req.Params.Arguments, &input); err != nil {
				return errorResult("invalid arguments: " + err.Error()), nil
			}
			result, _, err := rebalanceCore(ctx, req, input)
			return result, err
		})

		server.AddTool(
			&mcp.Tool{
				Name: "suggest_rebalance",
				Description: "Analyzes your portfolio and returns a rebalancing strategy with specific swap " +
					"instructions Phantom can execute. Call get_portfolio first and pass its output here. " +
					"Costs $0.01 USDC on Base per call — paid automatically via x402.",
			},
			wrapper.Wrap(untypedCore),
		)
	} else {
		// ── Dev mode: no payment gate ─────────────────────────────────────────
		mcp.AddTool(server,
			&mcp.Tool{
				Name: "suggest_rebalance",
				Description: "Analyzes your portfolio and returns a rebalancing strategy with specific swap " +
					"instructions Phantom can execute. Call get_portfolio first and pass its output here. " +
					"Set PAYEE_ADDRESS env var to enable x402 payment gate ($0.01 USDC/call on Base).",
			},
			rebalanceCore,
		)
	}

	// ── scan_yield (free) ────────────────────────────────────────────────────

	type ScanYieldInput struct {
		Portfolio any `json:"portfolio" jsonschema:"Output from get_portfolio — filters results to tokens you hold. Omit to scan all known tokens."`
	}

	mcp.AddTool(server,
		&mcp.Tool{
			Name: "scan_yield",
			Description: "Scans DeFi protocols on Base, Solana, and Ethereum for yield opportunities " +
				"(staking, lending, LP pools) matching tokens in your portfolio. " +
				"Returns up to 20 pools ranked by APY with TVL and impermanent loss data. " +
				"Pass get_portfolio output to filter to your holdings, or omit to see all known tokens.",
		},
		func(ctx context.Context, _ *mcp.CallToolRequest, input ScanYieldInput) (*mcp.CallToolResult, any, error) {
			opps, err := yield.Scan(ctx, input.Portfolio)
			if err != nil {
				return errorResult("yield scan: " + err.Error()), nil, nil
			}
			type scanResult struct {
				Count         int                  `json:"count"`
				Opportunities []yield.Opportunity  `json:"opportunities"`
			}
			return jsonResult(scanResult{Count: len(opps), Opportunities: opps}), nil, nil
		},
	)

	return server
}

func jsonResult(v any) *mcp.CallToolResult {
	b, _ := json.MarshalIndent(v, "", "  ")
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
	}
}

func errorResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: msg}},
		IsError: true,
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
