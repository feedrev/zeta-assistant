// Package localtools регистрирует локальные MCP-инструменты Zeta Assistant.
package localtools

import (
	"context"
	"database/sql"

	"zeta-assistant/internal/localdb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type addHostInput struct {
	ProjectID int64  `json:"projectId"`
	Alias     string `json:"alias" jsonschema:"Non-empty host alias"`
	BaseURL   string `json:"baseUrl" jsonschema:"Full HTTP(S) Zeta API base URL"`
}

type renameHostInput struct {
	Alias    string `json:"alias" jsonschema:"Existing host alias"`
	NewAlias string `json:"newAlias" jsonschema:"New non-empty host alias"`
}

type setHostProjectInput struct {
	Alias     string `json:"alias"`
	ProjectID int64  `json:"projectId"`
}

type hostOutput struct {
	Host localdb.Host `json:"host"`
}

type hostsOutput struct {
	Hosts []localdb.Host `json:"hosts"`
}

// RegisterHosts регистрирует локальные инструменты со встроенными схемами.
// SDK формирует structuredContent и текстовый JSON, преобразуя ошибки в isError.
func RegisterHosts(server *mcp.Server, db *sql.DB) {
	addTool := &mcp.Tool{
		Name:         "host_add",
		InputSchema:  mustLoadSchema("host_add.input.json"),
		OutputSchema: mustLoadSchema("host_add.output.json"),
		Description:  "Register a Zeta API host locally; does not contact it or select it",
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
	}

	addHandler := func(ctx context.Context, req *mcp.CallToolRequest, input addHostInput) (*mcp.CallToolResult, hostOutput, error) {
		host, err := localdb.AddHost(ctx, db, input.Alias, input.BaseURL, input.ProjectID)
		return nil, hostOutput{Host: host}, err
	}

	mcp.AddTool(server, addTool, addHandler)

	listTool := &mcp.Tool{
		Name:         "hosts_list",
		InputSchema:  mustLoadSchema("hosts_list.input.json"),
		OutputSchema: mustLoadSchema("hosts_list.output.json"),
		Description:  "List locally registered hosts in ID order with their current selection flag",
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}

	listHandler := func(ctx context.Context, req *mcp.CallToolRequest, input struct{}) (*mcp.CallToolResult, hostsOutput, error) {
		hosts, err := localdb.ListHosts(ctx, db)
		return nil, hostsOutput{Hosts: hosts}, err
	}

	mcp.AddTool(server, listTool, listHandler)

	renameTool := &mcp.Tool{
		Name:         "host_rename",
		InputSchema:  mustLoadSchema("host_rename.input.json"),
		OutputSchema: mustLoadSchema("host_rename.output.json"),
		Description:  "Rename a registered host alias locally, preserving its ID, URL and selection",
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
	}

	renameHandler := func(ctx context.Context, req *mcp.CallToolRequest, input renameHostInput) (*mcp.CallToolResult, hostOutput, error) {
		host, err := localdb.RenameHost(ctx, db, input.Alias, input.NewAlias)
		return nil, hostOutput{Host: host}, err
	}

	mcp.AddTool(server, renameTool, renameHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:         "host_set_project",
		Description:  "Explicitly change a registered host's project locally; preserves host identity, URL and current selection, without HTTP or moving knowledge",
		InputSchema:  mustLoadSchema("host_set_project.input.json"),
		OutputSchema: mustLoadSchema("host_set_project.output.json"),
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false), IdempotentHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input setHostProjectInput) (*mcp.CallToolResult, hostOutput, error) {
		host, err := localdb.SetHostProject(ctx, db, input.Alias, input.ProjectID)
		return nil, hostOutput{Host: host}, err
	})
}
