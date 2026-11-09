package remotetools

import (
	"context"
	"database/sql"
	"encoding/json"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/localdb"

	"github.com/google/jsonschema-go/jsonschema"
)

// resolveToolInput проверяет аргументы до фиксации снимка хоста.
func resolveToolInput(ctx context.Context, db *sql.DB, raw json.RawMessage, schema *jsonschema.Resolved) (map[string]any, localdb.HostContext, *api.AdapterError) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, localdb.HostContext{}, &api.AdapterError{Code: "INVALID_ARGUMENT", Message: "Arguments must be an object"}
	}
	if err := schema.Validate(fields); err != nil {
		return nil, localdb.HostContext{}, &api.AdapterError{Code: "INVALID_ARGUMENT", Message: err.Error()}
	}
	var alias *string
	if value, ok := fields["host"]; ok {
		alias = new(value.(string))
	}
	host, hostError := resolveAPIHost(ctx, db, alias)
	return fields, host, hostError
}
