package remotetools

import (
	"context"
	"net/http"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterJournalClear(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("journal_clear.input.json")
	tool := &mcp.Tool{
		Name:         "journal_clear",
		Description:  "Delete historical request records for exactly one scenario filter or noScenario=true. noScenario=true selects historical records without scenario attribution; it does not test whether a scenario is currently active. Preserves scenarios, runtime mappings and workspace files. May partially clear on failure; no automatic retries",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("journal_clear.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(true), IdempotentHint: false, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fields, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		var scenario *string
		if value, ok := fields["scenario"]; ok {
			scenario = new(value.(string))
		}
		noScenario, _ := fields["noScenario"].(bool)
		response, adapterError := client.ClearJournal(ctx, host.BaseURL, scenario, noScenario)
		return apiMutationResult(host.Alias, response, adapterError, http.StatusNoContent)
	}

	server.AddTool(tool, handler)
}
