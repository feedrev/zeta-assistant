package remotetools

import (
	"context"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterJournalList(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("journal_list.input.json")
	tool := &mcp.Tool{
		Name:         "journal_list",
		Description:  "Read one page of historical request summaries. Optional scenario and noScenario=true are mutually exclusive; noScenario selects historical unattributed records, independent of the active scenario. unmatched=true selects unmatched requests; false or omission selects all. Defaults: limit=50, offset=0. Offset is not a stable cursor; no automatic pagination or detail reads",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("journal_list.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fields, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		options := api.JournalListOptions{}
		if value, ok := fields["scenario"]; ok {
			options.Scenario = new(value.(string))
		}
		options.NoScenario, _ = fields["noScenario"].(bool)
		if value, ok := fields["unmatched"]; ok {
			options.Unmatched = new(value.(bool))
		}
		if value, ok := fields["limit"]; ok {
			options.Limit = new(int(value.(float64)))
		}
		if value, ok := fields["offset"]; ok {
			options.Offset = new(int(value.(float64)))
		}
		response, adapterError := client.ListJournal(ctx, host.BaseURL, options)
		return apiReadResult(host.Alias, response, adapterError)
	}

	server.AddTool(tool, handler)
}
