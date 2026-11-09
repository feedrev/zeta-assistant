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

type indexPutInput struct {
	Host    *string         `json:"host"`
	Area    string          `json:"area"`
	Path    string          `json:"path"`
	Kind    string          `json:"kind"`
	Summary json.RawMessage `json:"summary"`
}

type indexPutOutput struct {
	Host  localdb.HostContext `json:"host"`
	Entry localdb.IndexEntry  `json:"entry"`
}

func RegisterIndexPut(server *mcp.Server, db *sql.DB) {
	tool := &mcp.Tool{
		Name:         "index_put",
		Description:  "Save a local resource hint for an explicit registered host or the current host, without HTTP or synchronization. Omit summary to preserve it (null on creation), use null to clear it, or a non-whitespace string to replace it. Kind is required. Manual saves preserve lastSeenAt; they do not confirm remote existence or freshness.",
		InputSchema:  mustLoadSchema("index_put.input.json"),
		OutputSchema: mustLoadSchema("index_put.output.json"),
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false), IdempotentHint: true},
	}
	// Как в index_find, сохраняем точные int64 ID хоста без повторной
	// сериализации через float64 в типизированной обёртке SDK.
	var inputSchema jsonschema.Schema
	if err := json.Unmarshal(tool.InputSchema.(json.RawMessage), &inputSchema); err != nil {
		panic(err)
	}
	resolved, err := inputSchema.Resolve(nil)
	if err != nil {
		panic(fmt.Errorf("resolve index_put input schema: %w", err))
	}
	server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		output, err := putIndex(ctx, db, req.Params.Arguments, resolved)
		result := &mcp.CallToolResult{}
		if err != nil {
			result.SetError(err)
			return result, nil
		}
		raw, err := json.Marshal(output)
		if err != nil {
			result.SetError(fmt.Errorf("encode index_put result: %w", err))
			return result, nil
		}
		result.StructuredContent = json.RawMessage(raw)
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(raw)}}
		return result, nil
	})
}

func putIndex(ctx context.Context, db *sql.DB, raw json.RawMessage, schema *jsonschema.Resolved) (indexPutOutput, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return indexPutOutput{}, fmt.Errorf("decode index_put arguments: %w", err)
	}
	if err := schema.Validate(value); err != nil {
		return indexPutOutput{}, fmt.Errorf("validate index_put arguments: %w", err)
	}
	var input indexPutInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return indexPutOutput{}, fmt.Errorf("decode index_put arguments: %w", err)
	}
	// RawMessage равен nil только при отсутствии поля; явный null остаётся текстом "null".
	var summary *string
	if input.Summary != nil {
		if err := json.Unmarshal(input.Summary, &summary); err != nil {
			return indexPutOutput{}, fmt.Errorf("decode index_put summary: %w", err)
		}
	}
	host, err := localdb.ResolveHost(ctx, db, input.Host)
	if err != nil {
		return indexPutOutput{}, err
	}
	entry, err := localdb.PutIndex(ctx, db, host.ID, localdb.IndexPut{
		Area: input.Area, Path: input.Path, Kind: input.Kind, SummarySet: input.Summary != nil, Summary: summary,
	})
	if err != nil {
		return indexPutOutput{}, err
	}
	return indexPutOutput{Host: host, Entry: entry}, nil
}
