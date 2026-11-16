package remotetools

import (
	"context"
	"net/http"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterScenarioStop(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("scenarios_list.input.json")
	tool := &mcp.Tool{
		Name:         "scenario_stop",
		Description:  "Stop the active scenario or retry required cleanup by resetting all WireMock mappings, including persisted mappings; preserves workspace files and the request journal. A null activeScenario or empty mapping index does not prove cleanup succeeded. No automatic retries",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("scenario_stop.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(true), IdempotentHint: false, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		_, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.StopScenario(ctx, host.BaseURL)
		return apiMutationResult(host.Alias, response, adapterError, http.StatusOK)
	}

	server.AddTool(tool, handler)
}
