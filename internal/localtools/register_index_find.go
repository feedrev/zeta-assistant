package localtools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/big"

	"zeta-assistant/internal/localdb"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type indexFindInput struct {
	Host       *string      `json:"host"`
	Area       *string      `json:"area"`
	PathPrefix *string      `json:"pathPrefix"`
	Kind       *string      `json:"kind"`
	Q          string       `json:"q"`
	Limit      *json.Number `json:"limit"`
	Offset     json.Number  `json:"offset"`
}

type indexFindOutput struct {
	Host    localdb.HostContext  `json:"host"`
	Entries []localdb.IndexEntry `json:"entries"`
	Limit   int                  `json:"limit"`
	Offset  int64                `json:"offset"`
	HasMore bool                 `json:"hasMore"`
}

func RegisterIndexFind(server *mcp.Server, db *sql.DB) {
	tool := &mcp.Tool{
		Name:         "index_find",
		Description:  "Search local resource hints for an explicit registered host or the current host, without HTTP or synchronization. q is a literal substring compared using Go Unicode lowercase (ASCII and Cyrillic including Ё/ё), not full case folding; е/ё remain distinct. Other filters remain exact and case-sensitive; pathPrefix requires area and may end in /. lastSeenAt records only the last successful HTTP observation and does not guarantee freshness.",
		InputSchema:  mustLoadSchema("index_find.input.json"),
		OutputSchema: mustLoadSchema("index_find.output.json"),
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
		panic(fmt.Errorf("resolve index_find input schema: %w", err))
	}
	server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		output, err := findIndex(ctx, db, req.Params.Arguments, resolved)
		result := &mcp.CallToolResult{}
		if err != nil {
			result.SetError(err)
			return result, nil
		}
		raw, err := json.Marshal(output)
		if err != nil {
			result.SetError(fmt.Errorf("encode index_find result: %w", err))
			return result, nil
		}
		result.StructuredContent = json.RawMessage(raw)
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(raw)}}
		return result, nil
	})
}

func findIndex(ctx context.Context, db *sql.DB, raw json.RawMessage, schema *jsonschema.Resolved) (indexFindOutput, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return indexFindOutput{}, fmt.Errorf("decode index_find arguments: %w", err)
	}
	if err := schema.Validate(value); err != nil {
		return indexFindOutput{}, fmt.Errorf("validate index_find arguments: %w", err)
	}
	var input indexFindInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return indexFindOutput{}, fmt.Errorf("decode index_find arguments: %w", err)
	}
	options := localdb.IndexFindOptions{Area: input.Area, PathPrefix: input.PathPrefix, Kind: input.Kind, Q: input.Q}
	if input.Limit != nil {
		limit, err := indexFindInteger(*input.Limit)
		if err != nil || limit < 1 || limit > 100 {
			return indexFindOutput{}, fmt.Errorf("%w: limit must be an integer from 1 to 100", localdb.ErrInvalidArgument)
		}
		options.Limit = new(int(limit))
	}
	if input.Offset != "" {
		offset, err := indexFindInteger(input.Offset)
		if err != nil || offset < 0 {
			return indexFindOutput{}, fmt.Errorf("%w: offset must be an integer from 0 to 9223372036854775807", localdb.ErrInvalidArgument)
		}
		options.Offset = offset
	}
	host, err := localdb.ResolveHost(ctx, db, input.Host)
	if err != nil {
		return indexFindOutput{}, err
	}
	page, err := localdb.FindIndex(ctx, db, host.ID, options)
	if err != nil {
		return indexFindOutput{}, err
	}
	return indexFindOutput{Host: host, Entries: page.Entries, Limit: page.Limit, Offset: page.Offset, HasMore: page.HasMore}, nil
}

// JSON Schema допускает целые в формах 1.0 и 1e2.
// Разбираем точно, без округления больших int64 и малых дробных частей.
func indexFindInteger(number json.Number) (int64, error) {
	value, ok := new(big.Rat).SetString(string(number))
	if !ok || !value.IsInt() || !value.Num().IsInt64() {
		return 0, fmt.Errorf("%w: expected an int64 integer", localdb.ErrInvalidArgument)
	}
	return value.Num().Int64(), nil
}
