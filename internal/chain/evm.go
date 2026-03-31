package chain

import (
	"context"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
)

const erc20ABI = `[{"name":"balanceOf","type":"function","stateMutability":"view","inputs":[{"name":"account","type":"address"}],"outputs":[{"name":"","type":"uint256"}]}]`

type baseToken struct {
	address  common.Address
	symbol   string
	decimals int
}

// Well-known tokens on Base mainnet
var baseTokens = []baseToken{
	{common.HexToAddress("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"), "USDC", 6},
	{common.HexToAddress("0xcbB7C0000aB88B473b1f5aFd9ef808440eed33Bf"), "cbBTC", 8},
	{common.HexToAddress("0x4200000000000000000000000000000000000006"), "WETH", 18},
	{common.HexToAddress("0x50c5725949A6F0c72E6C4a641F24049A917DB0Cb"), "DAI", 18},
}

type TokenBalance struct {
	Symbol   string  `json:"symbol"`
	Balance  float64 `json:"balance"`
	USDValue *float64 `json:"usdValue"` // nil until price feeds are added
}

type EVMPortfolio struct {
	Address string                  `json:"address"`
	Chain   string                  `json:"chain"`
	Tokens  map[string]TokenBalance `json:"tokens"`
}

func GetBasePortfolio(ctx context.Context, rpcURL, address string) (*EVMPortfolio, error) {
	client, err := ethclient.DialContext(ctx, rpcURL)
	if err != nil {
		return nil, err
	}
	defer client.Close()

	parsedABI, err := abi.JSON(strings.NewReader(erc20ABI))
	if err != nil {
		return nil, err
	}

	addr := common.HexToAddress(address)

	// Fetch ETH balance + all ERC-20 balances concurrently
	type result struct {
		symbol  string
		balance *big.Int
		decimals int
		err     error
	}
	results := make(chan result, len(baseTokens)+1)

	// Native ETH
	go func() {
		bal, err := client.BalanceAt(ctx, addr, nil)
		results <- result{"ETH", bal, 18, err}
	}()

	// ERC-20 tokens
	for _, token := range baseTokens {
		t := token
		go func() {
			data, err := parsedABI.Pack("balanceOf", addr)
			if err != nil {
				results <- result{t.symbol, nil, t.decimals, err}
				return
			}
			raw, err := client.CallContract(ctx, ethereum.CallMsg{To: &t.address, Data: data}, nil)
			if err != nil {
				results <- result{t.symbol, nil, t.decimals, err}
				return
			}
			unpacked, err := parsedABI.Unpack("balanceOf", raw)
			if err != nil || len(unpacked) == 0 {
				results <- result{t.symbol, big.NewInt(0), t.decimals, err}
				return
			}
			results <- result{t.symbol, unpacked[0].(*big.Int), t.decimals, nil}
		}()
	}

	tokens := make(map[string]TokenBalance)
	for range len(baseTokens) + 1 {
		r := <-results
		if r.err != nil {
			continue
		}
		balance := toFloat(r.balance, r.decimals)
		// Always include ETH; skip zero-balance ERC-20s
		if r.symbol == "ETH" || balance > 0 {
			tokens[r.symbol] = TokenBalance{Symbol: r.symbol, Balance: balance}
		}
	}

	return &EVMPortfolio{Address: address, Chain: "base", Tokens: tokens}, nil
}

func toFloat(n *big.Int, decimals int) float64 {
	if n == nil {
		return 0
	}
	divisor := new(big.Float).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil))
	result, _ := new(big.Float).Quo(new(big.Float).SetInt(n), divisor).Float64()
	return result
}
