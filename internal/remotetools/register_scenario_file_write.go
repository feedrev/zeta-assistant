package remotetools

import (
	"context"
	"net/http"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterScenarioFileWrite(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("scenario_file_write.input.json")
	tool := &mcp.Tool{
		Name:         "scenario_file_write",
		Description:  "Overwrite an existing scenario file; may update WireMock mappings or trigger runtime cleanup on failure; does not create files",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("scenario_file_write.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(true), IdempotentHint: false, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fields, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.WriteScenarioFile(ctx, host.BaseURL, fields["path"].(string), fields["content"].(string))
		return apiMutationResult(host.Alias, response, adapterError, http.StatusOK)
	}

	server.AddTool(tool, handler)
}
