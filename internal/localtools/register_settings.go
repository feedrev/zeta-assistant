package localtools

import (
	"context"
	"database/sql"

	"zeta-assistant/internal/localdb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func RegisterSettings(server *mcp.Server, db *sql.DB) {
	getTool := &mcp.Tool{
		Name:         "settings_get",
		InputSchema:  mustLoadSchema("settings_get.input.json"),
		OutputSchema: mustLoadSchema("settings_get.output.json"),
		Description:  "Get the global username and current host registration, with null for unset values",
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}

	getHandler := func(ctx context.Context, req *mcp.CallToolRequest, input struct{}) (*mcp.CallToolResult, localdb.Settings, error) {
		settings, err := localdb.GetSettings(ctx, db)
		return nil, settings, err
	}

	mcp.AddTool(server, getTool, getHandler)

	updateTool := &mcp.Tool{
		Name:         "settings_update",
		InputSchema:  mustLoadSchema("settings_update.input.json"),
		OutputSchema: mustLoadSchema("settings_update.output.json"),
		Description:  "Atomically update only supplied settings; omit a field to keep it, use null to clear it. No HTTP calls or directory creation",
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
	}

	updateHandler := func(ctx context.Context, req *mcp.CallToolRequest, input map[string]*string) (*mcp.CallToolResult, localdb.Settings, error) {
		// Наличие ключа map отличает отсутствие поля от null, чего не позволяет обычное поле *string.
		username, usernameSet := input["username"]
		host, hostSet := input["currentHost"]
		settings, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{
			UsernameSet: usernameSet, Username: username,
			CurrentHostSet: hostSet, CurrentHost: host,
		})
		return nil, settings, err
	}

	mcp.AddTool(server, updateTool, updateHandler)
}
