package remotetools

import (
	"context"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterFileRead(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("file_read.input.json")
	tool := &mcp.Tool{
		Name:         "file_read",
		Description:  "Read one existing UTF-8 text file from scenarios or shared responses; content stays a string, preserving BOM and line endings",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("file_read.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fields, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.ReadFile(ctx, host.BaseURL, fields["area"].(string), fields["path"].(string))
		return apiReadResult(host.Alias, response, adapterError)
	}

	server.AddTool(tool, handler)
}
