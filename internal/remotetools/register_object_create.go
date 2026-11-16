package remotetools

import (
	"context"
	"net/http"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterObjectCreate(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("object_create.input.json")
	tool := &mcp.Tool{
		Name:         "object_create",
		Description:  "Create one empty file, directory, or scenario; scenario creation adds a mappings directory on the server and scenario-operation failures may trigger runtime cleanup. Does not overwrite objects or create parent chains",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("object_create.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(true), IdempotentHint: false, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fields, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.CreateObject(ctx, host.BaseURL, fields["area"].(string), fields["path"].(string), fields["type"].(string))
		return apiMutationResult(host.Alias, response, adapterError, http.StatusCreated)
	}

	server.AddTool(tool, handler)
}
