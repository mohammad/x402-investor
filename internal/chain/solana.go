package chain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// Known SPL token mint addresses → symbols
var knownMints = map[string]string{
	"EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v": "USDC",
	"Es9vMFrzaCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB": "USDT",
	"mSoLzYCxHdYgdzU16g5QSh3i5K3z3KZK7ytfqcJm7So": "mSOL",
	"J1toso1uCk3RLmjorhTtrVwY9HJ7X8V9yYac6Y7kGCPn": "jitoSOL",
}

type SolanaPortfolio struct {
	Address string                  `json:"address"`
	Chain   string                  `json:"chain"`
	Tokens  map[string]TokenBalance `json:"tokens"`
}

// rpcRequest / rpcResponse handle raw Solana JSON-RPC calls.
type rpcRequest struct {
	Jsonrpc string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  []any  `json:"params"`
}

func rpcCall(ctx context.Context, endpoint string, req rpcRequest, out any) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out)
}

func GetSolanaPortfolio(ctx context.Context, rpcURL, address string) (*SolanaPortfolio, error) {
	tokens := make(map[string]TokenBalance)

	// ── Native SOL balance ────────────────────────────────────────────────────
	var balResp struct {
		Result struct {
			Value int64 `json:"value"`
		} `json:"result"`
	}
	if err := rpcCall(ctx, rpcURL, rpcRequest{
		Jsonrpc: "2.0", ID: 1, Method: "getBalance",
		Params: []any{address, map[string]string{"commitment": "confirmed"}},
	}, &balResp); err != nil {
		return nil, fmt.Errorf("getBalance: %w", err)
	}
	tokens["SOL"] = TokenBalance{Symbol: "SOL", Balance: float64(balResp.Result.Value) / 1e9}

	// ── SPL token accounts ────────────────────────────────────────────────────
	var tokenResp struct {
		Result struct {
			Value []struct {
				Account struct {
					Data struct {
						Parsed struct {
							Info struct {
								Mint        string `json:"mint"`
								TokenAmount struct {
									UIAmount float64 `json:"uiAmount"`
								} `json:"tokenAmount"`
							} `json:"info"`
						} `json:"parsed"`
					} `json:"data"`
				} `json:"account"`
			} `json:"value"`
		} `json:"result"`
	}
	if err := rpcCall(ctx, rpcURL, rpcRequest{
		Jsonrpc: "2.0", ID: 2, Method: "getTokenAccountsByOwner",
		Params: []any{
			address,
			map[string]string{"programId": "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"},
			map[string]string{"encoding": "jsonParsed", "commitment": "confirmed"},
		},
	}, &tokenResp); err != nil {
		return nil, fmt.Errorf("getTokenAccountsByOwner: %w", err)
	}

	for _, item := range tokenResp.Result.Value {
		info := item.Account.Data.Parsed.Info
		if info.TokenAmount.UIAmount <= 0 {
			continue
		}
		symbol, ok := knownMints[info.Mint]
		if !ok {
			symbol = info.Mint[:4] + "..." + info.Mint[len(info.Mint)-4:]
		}
		// Sum in case multiple accounts hold the same token
		existing := tokens[symbol]
		tokens[symbol] = TokenBalance{Symbol: symbol, Balance: existing.Balance + info.TokenAmount.UIAmount}
	}

	return &SolanaPortfolio{Address: address, Chain: "solana", Tokens: tokens}, nil
}
