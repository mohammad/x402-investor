package main

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestToolsRegistered(t *testing.T) {
	// Build the server the same way main() does, but without starting it
	server := buildServer("", "", "", "", "")

	t1, t2 := mcp.NewInMemoryTransports()
	ctx := context.Background()

	ss, err := server.Connect(ctx, t1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	resp, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	names := map[string]bool{}
	for _, tool := range resp.Tools {
		names[tool.Name] = true
		t.Logf("tool: %s — %s", tool.Name, tool.Description)
	}

	if !names["get_portfolio"] {
		t.Error("missing get_portfolio tool")
	}
	if !names["suggest_rebalance"] {
		t.Error("missing suggest_rebalance tool")
	}
}
