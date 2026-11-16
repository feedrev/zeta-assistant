package remotetools

import (
	"context"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterResponseFilesTree(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("response_files_tree.input.json")
	tool := &mcp.Tool{
		Name:         "response_files_tree",
		Description:  "Read the complete response file tree; relative paths are formed from node names",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("response_files_tree.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		_, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.ResponseFilesTree(ctx, host.BaseURL)
		return apiReadResult(host.Alias, response, adapterError)
	}

	server.AddTool(tool, handler)
}
