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

type knowledgeFindInput struct {
	Host       *string      `json:"host"`
	Area       *string      `json:"area"`
	PathPrefix *string      `json:"pathPrefix"`
	ID         *json.Number `json:"id"`
	Q          string       `json:"q"`
	Limit      *json.Number `json:"limit"`
	Offset     json.Number  `json:"offset"`
}

type knowledgeFindOutput struct {
	Host    localdb.HostContext      `json:"host"`
	Entries []localdb.KnowledgeEntry `json:"entries"`
	Limit   int                      `json:"limit"`
	Offset  int64                    `json:"offset"`
	HasMore bool                     `json:"hasMore"`
}

func RegisterKnowledgeFind(server *mcp.Server, db *sql.DB) {
	tool := &mcp.Tool{
		Name:         "knowledge_find",
		Description:  "Search local knowledge in the project of an explicit registered host or the current host, without HTTP or changes. Omit area to search all areas; area=null selects project-wide notes. Filters combine with AND. q is a literal substring compared using Go Unicode lowercase (ASCII and Cyrillic including Ё/ё), not full case folding; е/ё remain distinct. Other filters remain exact and case-sensitive; pathPrefix requires non-null area. Sources are historical references, not proof of current server state.",
		InputSchema:  mustLoadSchema("knowledge_find.input.json"),
		OutputSchema: mustLoadSchema("knowledge_find.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
	// Типизированная обёртка SDK при повторной сериализации округляет через float64
	// большие int64 offset и ID. Проверяем JSON без его перезаписи.
	var inputSchema jsonschema.Schema
	if err := json.Unmarshal(tool.InputSchema.(json.RawMessage), &inputSchema); err != nil {
		panic(err)
	}
	resolved, err := inputSchema.Resolve(nil)
	if err != nil {
		panic(fmt.Errorf("resolve knowledge_find input schema: %w", err))
	}
	server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		output, err := findKnowledge(ctx, db, req.Params.Arguments, resolved)
		result := &mcp.CallToolResult{}
		if err != nil {
			result.SetError(err)
			return result, nil
		}
		raw, err := json.Marshal(output)
		if err != nil {
			result.SetError(fmt.Errorf("encode knowledge_find result: %w", err))
			return result, nil
		}
		result.StructuredContent = json.RawMessage(raw)
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(raw)}}
		return result, nil
	})
}

func findKnowledge(ctx context.Context, db *sql.DB, raw json.RawMessage, schema *jsonschema.Resolved) (knowledgeFindOutput, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return knowledgeFindOutput{}, fmt.Errorf("decode knowledge_find arguments: %w", err)
	}
	if err := schema.Validate(value); err != nil {
		return knowledgeFindOutput{}, fmt.Errorf("validate knowledge_find arguments: %w", err)
	}
	var input knowledgeFindInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return knowledgeFindOutput{}, fmt.Errorf("decode knowledge_find arguments: %w", err)
	}
	options := localdb.KnowledgeFindOptions{Area: input.Area, PathPrefix: input.PathPrefix, Q: input.Q}
	_, options.AreaSet = value.(map[string]any)["area"]
	if input.ID != nil {
		id, err := indexFindInteger(*input.ID)
		if err != nil || id <= 0 {
			return knowledgeFindOutput{}, fmt.Errorf("%w: knowledge ID must be a positive int64 integer", localdb.ErrInvalidArgument)
		}
		options.ID = new(id)
	}
	if input.Limit != nil {
		limit, err := indexFindInteger(*input.Limit)
		if err != nil || limit < 1 || limit > 100 {
			return knowledgeFindOutput{}, fmt.Errorf("%w: limit must be an integer from 1 to 100", localdb.ErrInvalidArgument)
		}
		options.Limit = new(int(limit))
	}
	if input.Offset != "" {
		offset, err := indexFindInteger(input.Offset)
		if err != nil || offset < 0 {
			return knowledgeFindOutput{}, fmt.Errorf("%w: offset must be an integer from 0 to 9223372036854775807", localdb.ErrInvalidArgument)
		}
		options.Offset = offset
	}
	host, err := localdb.ResolveHost(ctx, db, input.Host)
	if err != nil {
		return knowledgeFindOutput{}, err
	}
	page, err := localdb.FindKnowledge(ctx, db, host.ProjectID, options)
	if err != nil {
		return knowledgeFindOutput{}, err
	}
	return knowledgeFindOutput{Host: host, Entries: page.Entries, Limit: page.Limit, Offset: page.Offset, HasMore: page.HasMore}, nil
}
