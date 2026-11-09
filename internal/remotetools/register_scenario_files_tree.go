package remotetools

import (
	"context"
	"database/sql"

	"zeta-assistant/internal/api"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterScenarioFilesTree(server *mcp.Server, db *sql.DB, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("scenario_files_tree.input.json")
	tool := &mcp.Tool{
		Name:         "scenario_files_tree",
		Description:  "Read the complete scenario file tree; relative paths are formed from node names",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("scenario_files_tree.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		_, host, inputError := resolveToolInput(ctx, db, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.ScenarioFilesTree(ctx, host.BaseURL)
		return apiReadResult(host.Alias, response, adapterError)
	}

	server.AddTool(tool, handler)
}
