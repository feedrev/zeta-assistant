package remotetools

import (
	"context"
	"net/http"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterScenarioActivate(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("scenario_activate.input.json")
	tool := &mcp.Tool{
		Name:         "scenario_activate",
		Description:  "Activate a scenario by replacing the current WireMock mocks and clearing the request journal, even for the same path. On failure the runtime may be cleared or require cleanup; the previous scenario is not automatically restored",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("scenario_activate.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(true), IdempotentHint: false, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fields, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.ActivateScenario(ctx, host.BaseURL, fields["path"].(string))
		return apiMutationResult(host.Alias, response, adapterError, http.StatusOK)
	}

	server.AddTool(tool, handler)
}
