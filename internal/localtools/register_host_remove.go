package localtools

import (
	"context"
	"encoding/json"
	"fmt"

	"zeta-assistant/internal/config"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type hostRemoveInput struct {
	Alias string `json:"alias"`
}

func RegisterHostRemove(server *mcp.Server, store *config.Store) {
	tool := &mcp.Tool{
		Name:         "host_remove",
		Description:  "Remove an existing host by its exact alias, atomically clearing its current selection if selected. Preserves projects, username, knowledge, historical sources and other hosts. No HTTP or synchronization. Missing aliases, including repeated deletion, are errors.",
		InputSchema:  mustLoadSchema("host_remove.input.json"),
		OutputSchema: mustLoadSchema("host_remove.output.json"),
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false), IdempotentHint: true},
	}
	// Сохраняем точные счётчики int64 без повторной сериализации типизированным SDK.
	var inputSchema jsonschema.Schema
	if err := json.Unmarshal(tool.InputSchema.(json.RawMessage), &inputSchema); err != nil {
		panic(err)
	}
	resolved, err := inputSchema.Resolve(nil)
	if err != nil {
		panic(fmt.Errorf("resolve host_remove input schema: %w", err))
	}
	server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		output, err := removeHost(ctx, store, req.Params.Arguments, resolved)
		result := &mcp.CallToolResult{}
		if err != nil {
			result.SetError(err)
			return result, nil
		}
		raw, err := json.Marshal(output)
		if err != nil {
			result.SetError(fmt.Errorf("encode host_remove result: %w", err))
			return result, nil
		}
		result.StructuredContent = json.RawMessage(raw)
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(raw)}}
		return result, nil
	})
}

func removeHost(ctx context.Context, store *config.Store, raw json.RawMessage, schema *jsonschema.Resolved) (config.HostRemoval, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return config.HostRemoval{}, fmt.Errorf("decode host_remove arguments: %w", err)
	}
	if err := schema.Validate(value); err != nil {
		return config.HostRemoval{}, fmt.Errorf("validate host_remove arguments: %w", err)
	}
	var input hostRemoveInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return config.HostRemoval{}, fmt.Errorf("decode host_remove arguments: %w", err)
	}
	return store.RemoveHost(ctx, input.Alias)
}
