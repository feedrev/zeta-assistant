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

type hostUpdateURLInput struct {
	Alias   string `json:"alias"`
	BaseURL string `json:"baseUrl"`
}

type hostUpdateURLOutput struct {
	Host localdb.HostContext `json:"host"`
}

func RegisterHostUpdateURL(server *mcp.Server, db *sql.DB) {
	tool := &mcp.Tool{
		Name:         "host_update_url",
		Description:  "Update the base URL of an existing host selected by its exact alias. Preserves registration ID, alias, project, current selection, resource index, knowledge and historical sources. No HTTP, synchronization, knowledge checks or additional confirmation. Repeating the same URL succeeds.",
		InputSchema:  mustLoadSchema("host_update_url.input.json"),
		OutputSchema: mustLoadSchema("host_update_url.output.json"),
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false), IdempotentHint: true},
	}
	// Сохраняем точные int64 ID хоста и проекта без повторной сериализации типизированным SDK.
	var inputSchema jsonschema.Schema
	if err := json.Unmarshal(tool.InputSchema.(json.RawMessage), &inputSchema); err != nil {
		panic(err)
	}
	resolved, err := inputSchema.Resolve(nil)
	if err != nil {
		panic(fmt.Errorf("resolve host_update_url input schema: %w", err))
	}
	server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		output, err := updateHostURL(ctx, db, req.Params.Arguments, resolved)
		result := &mcp.CallToolResult{}
		if err != nil {
			result.SetError(err)
			return result, nil
		}
		raw, err := json.Marshal(output)
		if err != nil {
			result.SetError(fmt.Errorf("encode host_update_url result: %w", err))
			return result, nil
		}
		result.StructuredContent = json.RawMessage(raw)
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(raw)}}
		return result, nil
	})
}

func updateHostURL(ctx context.Context, db *sql.DB, raw json.RawMessage, schema *jsonschema.Resolved) (hostUpdateURLOutput, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return hostUpdateURLOutput{}, fmt.Errorf("decode host_update_url arguments: %w", err)
	}
	if err := schema.Validate(value); err != nil {
		return hostUpdateURLOutput{}, fmt.Errorf("validate host_update_url arguments: %w", err)
	}
	var input hostUpdateURLInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return hostUpdateURLOutput{}, fmt.Errorf("decode host_update_url arguments: %w", err)
	}
	host, err := localdb.UpdateHostURL(ctx, db, input.Alias, input.BaseURL)
	if err != nil {
		return hostUpdateURLOutput{}, err
	}
	return hostUpdateURLOutput{Host: host}, nil
}
