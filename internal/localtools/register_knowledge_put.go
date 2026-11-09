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

type knowledgePutInput struct {
	Host    *string      `json:"host"`
	ID      *json.Number `json:"id"`
	Area    *string      `json:"area"`
	Path    *string      `json:"path"`
	Title   string       `json:"title"`
	Body    string       `json:"body"`
	Sources []string     `json:"sources"`
}

type knowledgePutOutput struct {
	Host  localdb.HostContext    `json:"host"`
	Entry localdb.KnowledgeEntry `json:"entry"`
}

func RegisterKnowledgePut(server *mcp.Server, db *sql.DB) {
	tool := &mcp.Tool{
		Name:         "knowledge_put",
		Description:  "Create local project knowledge without id, or fully replace a project note by id, using an explicit registered host or the current host. Omitted area/path become null on replacement. Sources retain their text, order and duplicates; they are historical references, not proof of current server state. No HTTP or changes to settings/index. Repeated creation without id creates another note.",
		InputSchema:  mustLoadSchema("knowledge_put.input.json"),
		OutputSchema: mustLoadSchema("knowledge_put.output.json"),
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false), IdempotentHint: false},
	}
	// Как в knowledge_find, сохраняем точные входные и выходные ID
	// без повторной сериализации через float64 в типизированной обёртке SDK.
	var inputSchema jsonschema.Schema
	if err := json.Unmarshal(tool.InputSchema.(json.RawMessage), &inputSchema); err != nil {
		panic(err)
	}
	resolved, err := inputSchema.Resolve(nil)
	if err != nil {
		panic(fmt.Errorf("resolve knowledge_put input schema: %w", err))
	}
	server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		output, err := putKnowledge(ctx, db, req.Params.Arguments, resolved)
		result := &mcp.CallToolResult{}
		if err != nil {
			result.SetError(err)
			return result, nil
		}
		raw, err := json.Marshal(output)
		if err != nil {
			result.SetError(fmt.Errorf("encode knowledge_put result: %w", err))
			return result, nil
		}
		result.StructuredContent = json.RawMessage(raw)
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(raw)}}
		return result, nil
	})
}

func putKnowledge(ctx context.Context, db *sql.DB, raw json.RawMessage, schema *jsonschema.Resolved) (knowledgePutOutput, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return knowledgePutOutput{}, fmt.Errorf("decode knowledge_put arguments: %w", err)
	}
	if err := schema.Validate(value); err != nil {
		return knowledgePutOutput{}, fmt.Errorf("validate knowledge_put arguments: %w", err)
	}
	var input knowledgePutInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return knowledgePutOutput{}, fmt.Errorf("decode knowledge_put arguments: %w", err)
	}
	var id *int64
	if input.ID != nil {
		value, err := indexFindInteger(*input.ID)
		if err != nil {
			return knowledgePutOutput{}, fmt.Errorf("decode knowledge_put id: %w", err)
		}
		id = new(value)
	}

	host, err := localdb.ResolveHost(ctx, db, input.Host)
	if err != nil {
		return knowledgePutOutput{}, err
	}
	entry, err := localdb.PutKnowledge(ctx, db, host.ProjectID, localdb.KnowledgePut{
		ID: id, Area: input.Area, Path: input.Path, Title: input.Title, Body: input.Body, Sources: input.Sources,
	})
	if err != nil {
		return knowledgePutOutput{}, err
	}
	return knowledgePutOutput{Host: host, Entry: entry}, nil
}
