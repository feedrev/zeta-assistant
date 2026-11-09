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

type indexRemoveInput struct {
	Host *string `json:"host"`
	Area string  `json:"area"`
	Path string  `json:"path"`
}

type indexRemoveOutput struct {
	Host    localdb.HostContext `json:"host"`
	Removed bool                `json:"removed"`
}

func RegisterIndexRemove(server *mcp.Server, db *sql.DB) {
	tool := &mcp.Tool{
		Name:         "index_remove",
		Description:  "Remove one local resource hint by exact area and path for an explicit registered host or the current host. Returns removed=false if absent, including repeated deletion. Does not contact Zeta, delete remote resources, remove descendants or change settings.",
		InputSchema:  mustLoadSchema("index_remove.input.json"),
		OutputSchema: mustLoadSchema("index_remove.output.json"),
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false), IdempotentHint: true},
	}
	// Как в остальных инструментах индекса, сохраняем точные int64 ID хоста в сообщении.
	var inputSchema jsonschema.Schema
	if err := json.Unmarshal(tool.InputSchema.(json.RawMessage), &inputSchema); err != nil {
		panic(err)
	}
	resolved, err := inputSchema.Resolve(nil)
	if err != nil {
		panic(fmt.Errorf("resolve index_remove input schema: %w", err))
	}
	server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		output, err := removeIndex(ctx, db, req.Params.Arguments, resolved)
		result := &mcp.CallToolResult{}
		if err != nil {
			result.SetError(err)
			return result, nil
		}
		raw, err := json.Marshal(output)
		if err != nil {
			result.SetError(fmt.Errorf("encode index_remove result: %w", err))
			return result, nil
		}
		result.StructuredContent = json.RawMessage(raw)
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(raw)}}
		return result, nil
	})
}

func removeIndex(ctx context.Context, db *sql.DB, raw json.RawMessage, schema *jsonschema.Resolved) (indexRemoveOutput, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return indexRemoveOutput{}, fmt.Errorf("decode index_remove arguments: %w", err)
	}
	if err := schema.Validate(value); err != nil {
		return indexRemoveOutput{}, fmt.Errorf("validate index_remove arguments: %w", err)
	}
	var input indexRemoveInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return indexRemoveOutput{}, fmt.Errorf("decode index_remove arguments: %w", err)
	}
	host, err := localdb.ResolveHost(ctx, db, input.Host)
	if err != nil {
		return indexRemoveOutput{}, err
	}
	removed, err := localdb.RemoveIndex(ctx, db, host.ID, input.Area, input.Path)
	if err != nil {
		return indexRemoveOutput{}, err
	}
	return indexRemoveOutput{Host: host, Removed: removed}, nil
}
