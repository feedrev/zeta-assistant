package remotetools

import (
	"context"
	"net/http"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterResponseFileWrite(server *mcp.Server, store *config.Store, client *api.Client) {
	inputSchema, resolved := mustResolveInputSchema("response_file_write.input.json")
	tool := &mcp.Tool{
		Name:         "response_file_write",
		Description:  "Overwrite an existing shared response file; affects future mock responses using bodyFileName, preserves text, and does not create files",
		InputSchema:  inputSchema,
		OutputSchema: mustLoadSchema("response_file_write.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(true), IdempotentHint: false, OpenWorldHint: new(true)},
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fields, host, inputError := resolveToolInput(ctx, store, req.Params.Arguments, resolved)
		if inputError != nil {
			return apiResult(apiEnvelope{Outcome: "error", AdapterError: inputError})
		}
		response, adapterError := client.WriteResponseFile(ctx, host.BaseURL, fields["path"].(string), fields["content"].(string))
		return apiMutationResult(host.Alias, response, adapterError, http.StatusOK)
	}

	server.AddTool(tool, handler)
}
