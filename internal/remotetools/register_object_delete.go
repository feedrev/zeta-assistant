package remotetools

import (
	"context"
	"net/http"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterObjectDelete(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("object_delete.input.json")
	tool := &mcp.Tool{
		Name:         "object_delete",
		Description:  "Delete an existing file or recursively delete a directory and its contents; may stop an active scenario or remove active WireMock mappings, and failures may trigger runtime cleanup. Response bodyFileName references are not repaired",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("object_delete.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(true), IdempotentHint: false, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fields, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.DeleteObject(ctx, host.BaseURL, fields["area"].(string), fields["path"].(string))
		return apiMutationResult(host.Alias, response, adapterError, http.StatusNoContent)
	}

	server.AddTool(tool, handler)
}
