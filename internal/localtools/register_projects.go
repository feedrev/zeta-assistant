package localtools

import (
	"context"

	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type (
	createProjectInput struct {
		Name string `json:"name"`
	}
	renameProjectInput struct {
		ProjectID int64  `json:"projectId"`
		NewName   string `json:"newName"`
	}
)

type projectOutput struct {
	Project config.Project `json:"project"`
}

func RegisterProjects(server *mcp.Server, store *config.Store) {
	mcp.AddTool(server, &mcp.Tool{
		Name:         "projects_list",
		Description:  "List projects and their registered hosts in ID order, including empty projects",
		InputSchema:  mustLoadSchema("projects_list.input.json"),
		OutputSchema: mustLoadSchema("projects_list.output.json"),
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, config.ProjectListing, error) {
		result, err := store.ListProjects(ctx)
		return nil, result, err
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:         "project_create",
		Description:  "Explicitly create a local project with a unique name; does not select a host",
		InputSchema:  mustLoadSchema("project_create.input.json"),
		OutputSchema: mustLoadSchema("project_create.output.json"),
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input createProjectInput) (*mcp.CallToolResult, projectOutput, error) {
		project, err := store.CreateProject(ctx, input.Name)
		return nil, projectOutput{Project: project}, err
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:         "project_rename",
		Description:  "Rename a local project by stable ID, preserving host associations",
		InputSchema:  mustLoadSchema("project_rename.input.json"),
		OutputSchema: mustLoadSchema("project_rename.output.json"),
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input renameProjectInput) (*mcp.CallToolResult, projectOutput, error) {
		project, err := store.RenameProject(ctx, input.ProjectID, input.NewName)
		return nil, projectOutput{Project: project}, err
	})
}
