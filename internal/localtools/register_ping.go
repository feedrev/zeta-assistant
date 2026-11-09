package localtools

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type PingInput struct{}

type PingOutput struct {
	Status string `json:"status"`
}

func RegisterPing(server *mcp.Server) {
	tool := &mcp.Tool{
		Name:         "ping",
		InputSchema:  mustLoadSchema("ping.input.json"),
		OutputSchema: mustLoadSchema("ping.output.json"),
		Description:  "Check that Zeta Assistant MCP is running",
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest, input PingInput) (*mcp.CallToolResult, PingOutput, error) {
		return nil, PingOutput{Status: "ok"}, nil
	}

	mcp.AddTool(server, tool, handler)
}
