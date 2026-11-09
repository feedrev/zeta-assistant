package localtools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"zeta-assistant/internal/localdb"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type hostRemoveInput struct {
	Alias      string `json:"alias"`
	PurgeLocal bool   `json:"purgeLocal"`
}

func RegisterHostRemove(server *mcp.Server, db *sql.DB) {
	tool := &mcp.Tool{
		Name:         "host_remove",
		Description:  "Remove an existing host by its exact alias. Without purgeLocal, refuses current hosts or hosts with local index entries. With purgeLocal=true, atomically clears its current selection and removes only its index and registration. Preserves projects, all knowledge, historical sources, username and other hosts. No HTTP or synchronization. Missing aliases, including repeated deletion, are errors.",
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
		output, err := removeHost(ctx, db, req.Params.Arguments, resolved)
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

func removeHost(ctx context.Context, db *sql.DB, raw json.RawMessage, schema *jsonschema.Resolved) (localdb.HostRemoval, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return localdb.HostRemoval{}, fmt.Errorf("decode host_remove arguments: %w", err)
	}
	if err := schema.Validate(value); err != nil {
		return localdb.HostRemoval{}, fmt.Errorf("validate host_remove arguments: %w", err)
	}
	var input hostRemoveInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return localdb.HostRemoval{}, fmt.Errorf("decode host_remove arguments: %w", err)
	}
	return localdb.RemoveHost(ctx, db, input.Alias, input.PurgeLocal)
}
