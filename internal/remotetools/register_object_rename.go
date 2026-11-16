package remotetools

import (
	"context"
	"net/http"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterObjectRename(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("object_rename.input.json")
	tool := &mcp.Tool{
		Name:         "object_rename",
		Description:  "Rename an existing object within its current parent; may stop an active scenario or change WireMock mappings, and failures may trigger runtime cleanup. Response bodyFileName references are not repaired",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("object_rename.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(true), IdempotentHint: false, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fields, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.RenameObject(ctx, host.BaseURL, fields["area"].(string), fields["path"].(string), fields["newName"].(string))
		return apiMutationResult(host.Alias, response, adapterError, http.StatusOK)
	}

	server.AddTool(tool, handler)
}
