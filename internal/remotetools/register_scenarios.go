package remotetools

import (
	"context"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterScenarios(server *mcp.Server, store *config.Store, client *api.Client) {
	// Нетипизированный обработчик SDK сохраняет обёртку и при ошибках валидации.
	inputSchema, resolved := mustResolveInputSchema("scenarios_list.input.json")
	tool := &mcp.Tool{
		Name:         "scenarios_list",
		Description:  "Read scenarios and runtime state from an explicit registered host or the current host",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("scenarios_list.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		_, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.ListScenarios(ctx, host.BaseURL)
		return apiReadResult(host.Alias, response, adapterError)
	}

	server.AddTool(tool, handler)
}
