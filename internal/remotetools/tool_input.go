package remotetools

import (
	"context"
	"encoding/json"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"

	"github.com/google/jsonschema-go/jsonschema"
)

// resolveToolInput проверяет аргументы до фиксации снимка хоста.
func resolveToolInput(ctx context.Context, store *config.Store, raw json.RawMessage, schema *jsonschema.Resolved) (map[string]any, config.HostContext, *api.AdapterError) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, config.HostContext{}, &api.AdapterError{Code: "INVALID_ARGUMENT", Message: "Arguments must be an object"}
	}
	if err := schema.Validate(fields); err != nil {
		return nil, config.HostContext{}, &api.AdapterError{Code: "INVALID_ARGUMENT", Message: err.Error()}
	}
	var alias *string
	if value, ok := fields["host"]; ok {
		alias = new(value.(string))
	}
	host, hostError := resolveAPIHost(ctx, store, alias)
	return fields, host, hostError
}
