package remotetools

import (
	"context"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterJournalGet(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("journal_get.input.json")
	tool := &mcp.Tool{
		Name:         "journal_get",
		Description:  "Read one detailed journal event using a full event UUID obtained from journal_list, not a mapping UUID. Preserves server redactions and the complete historical request, response and conditional mapping.definition. Does not list events, fetch files or reconstruct masked data",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("journal_get.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fields, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.GetJournal(ctx, host.BaseURL, fields["id"].(string))
		return apiReadResult(host.Alias, response, adapterError)
	}

	server.AddTool(tool, handler)
}
