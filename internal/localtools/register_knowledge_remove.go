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

type knowledgeRemoveInput struct {
	Host *string     `json:"host"`
	ID   json.Number `json:"id"`
}

type knowledgeRemoveOutput struct {
	Host    localdb.HostContext `json:"host"`
	Removed bool                `json:"removed"`
}

func RegisterKnowledgeRemove(server *mcp.Server, db *sql.DB) {
	tool := &mcp.Tool{
		Name:         "knowledge_remove",
		Description:  "Remove one local knowledge note by id in the project of an explicit registered host or the current host. Returns removed=false for missing, foreign or already deleted IDs. No HTTP, remote resource deletion or changes to settings/index. No bulk deletion.",
		InputSchema:  mustLoadSchema("knowledge_remove.input.json"),
		OutputSchema: mustLoadSchema("knowledge_remove.output.json"),
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false), IdempotentHint: true},
	}
	// Как в остальных инструментах знаний, сохраняем точные входные и выходные int64 ID.
	var inputSchema jsonschema.Schema
	if err := json.Unmarshal(tool.InputSchema.(json.RawMessage), &inputSchema); err != nil {
		panic(err)
	}
	resolved, err := inputSchema.Resolve(nil)
	if err != nil {
		panic(fmt.Errorf("resolve knowledge_remove input schema: %w", err))
	}
	server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		output, err := removeKnowledge(ctx, db, req.Params.Arguments, resolved)
		result := &mcp.CallToolResult{}
		if err != nil {
			result.SetError(err)
			return result, nil
		}
		raw, err := json.Marshal(output)
		if err != nil {
			result.SetError(fmt.Errorf("encode knowledge_remove result: %w", err))
			return result, nil
		}
		result.StructuredContent = json.RawMessage(raw)
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(raw)}}
		return result, nil
	})
}

func removeKnowledge(ctx context.Context, db *sql.DB, raw json.RawMessage, schema *jsonschema.Resolved) (knowledgeRemoveOutput, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return knowledgeRemoveOutput{}, fmt.Errorf("decode knowledge_remove arguments: %w", err)
	}
	if err := schema.Validate(value); err != nil {
		return knowledgeRemoveOutput{}, fmt.Errorf("validate knowledge_remove arguments: %w", err)
	}
	var input knowledgeRemoveInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return knowledgeRemoveOutput{}, fmt.Errorf("decode knowledge_remove arguments: %w", err)
	}
	id, err := indexFindInteger(input.ID)
	if err != nil {
		return knowledgeRemoveOutput{}, fmt.Errorf("decode knowledge_remove id: %w", err)
	}

	host, err := localdb.ResolveHost(ctx, db, input.Host)
	if err != nil {
		return knowledgeRemoveOutput{}, err
	}
	removed, err := localdb.RemoveKnowledge(ctx, db, host.ProjectID, id)
	if err != nil {
		return knowledgeRemoveOutput{}, err
	}
	return knowledgeRemoveOutput{Host: host, Removed: removed}, nil
}
