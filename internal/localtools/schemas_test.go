package localtools

import (
	"database/sql"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func resolvePublishedSchema(t *testing.T, value any) *jsonschema.Resolved {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatalf("schema is incompatible with the SDK: %v", err)
	}
	return resolved
}

func TestRegisteredLocalSchemasAndResults(t *testing.T) {
	ctx, session, _ := toolSession(t, func(server *mcp.Server, db *sql.DB) {
		RegisterPing(server)
		RegisterProjects(server, db)
		RegisterHosts(server, db)
		RegisterHostUpdateURL(server, db)
		RegisterHostRemove(server, db)
		RegisterSettings(server, db)
		RegisterIndexFind(server, db)
		RegisterIndexPut(server, db)
		RegisterIndexRemove(server, db)
		RegisterKnowledgeFind(server, db)
		RegisterKnowledgePut(server, db)
		RegisterKnowledgeRemove(server, db)
	})
	response, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"ping":             "ping",
		"knowledge_remove": "knowledge_remove",
		"knowledge_put":    "knowledge_put",
		"knowledge_find":   "knowledge_find",
		"index_find":       "index_find",
		"index_put":        "index_put",
		"index_remove":     "index_remove",
		"projects_list":    "projects_list",
		"project_create":   "project_create",
		"project_rename":   "project_rename",
		"host_add":         "host_add",
		"hosts_list":       "hosts_list",
		"host_rename":      "host_rename",
		"host_remove":      "host_remove",
		"host_update_url":  "host_update_url",
		"host_set_project": "host_set_project",
		"settings_get":     "settings_get",
		"settings_update":  "settings_update",
	}
	if len(response.Tools) != len(want) {
		t.Fatalf("unexpected local tools: %+v", response.Tools)
	}
	inputs := make(map[string]*jsonschema.Resolved)
	outputs := make(map[string]*jsonschema.Resolved)
	for _, tool := range response.Tools {
		name, ok := want[tool.Name]
		if !ok {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		for side, published := range map[string]any{
			"input":  tool.InputSchema,
			"output": tool.OutputSchema,
		} {
			var expected any
			if err := json.Unmarshal(mustLoadSchema(name+"."+side+".json"), &expected); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(published, expected) {
				t.Fatalf("%s %s schema differs from its embedded file", tool.Name, side)
			}
		}
		inputs[tool.Name] = resolvePublishedSchema(t, tool.InputSchema)
		outputs[tool.Name] = resolvePublishedSchema(t, tool.OutputSchema)
	}
	for _, tt := range []struct {
		name      string
		arguments map[string]any
	}{
		{"ping", map[string]any{}},
		{"projects_list", map[string]any{}},
		{"project_create", map[string]any{"name": "test"}},
		{"project_rename", map[string]any{"projectId": 1, "newName": "renamed project"}},
		{"hosts_list", map[string]any{}},
		{"settings_get", map[string]any{}},
		{"host_add", map[string]any{"alias": "qa", "projectId": 1, "baseUrl": "https://example.test/__zeta/api"}},
		{"host_rename", map[string]any{"alias": "qa", "newAlias": "renamed"}},
		{"host_set_project", map[string]any{"alias": "renamed", "projectId": 1}},
		{"host_update_url", map[string]any{"alias": "renamed", "baseUrl": "https://new.example/__zeta/api"}},
		{"settings_update", map[string]any{"username": "user", "currentHost": "renamed"}},
		{"index_find", map[string]any{}},
		{"knowledge_find", map[string]any{}},
		{"knowledge_put", map[string]any{"title": "Note", "body": "Body", "sources": []string{"source"}}},
		{"knowledge_remove", map[string]any{"id": 1}},
		{"index_put", map[string]any{"area": "responses", "path": "hint", "kind": "file", "summary": "test"}},
		{"index_remove", map[string]any{"area": "responses", "path": "hint"}},
		{"hosts_list", map[string]any{}},
		{"settings_get", map[string]any{}},
		{"settings_update", map[string]any{}},
		{"settings_update", map[string]any{"username": nil}},
		{"settings_update", map[string]any{"currentHost": nil}},
		{"host_remove", map[string]any{"alias": "renamed", "purgeLocal": true}},
	} {
		if err := inputs[tt.name].Validate(tt.arguments); err != nil {
			t.Fatalf("%s input rejected by published schema: %v", tt.name, err)
		}
		result := call(t, ctx, session, tt.name, tt.arguments)
		raw := successJSON(t, result)
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		if err := outputs[tt.name].Validate(value); err != nil {
			t.Fatalf("%s output violates published schema: %s: %v", tt.name, raw, err)
		}
	}
}

func TestPingTypedSDKValidation(t *testing.T) {
	ctx, session, _ := toolSession(t, func(server *mcp.Server, _ *sql.DB) {
		RegisterPing(server)
	})
	if got := string(successJSON(t, call(t, ctx, session, "ping", nil))); got != `{"status":"ok"}` {
		t.Fatalf("ping result changed: %s", got)
	}
	result := call(t, ctx, session, "ping", map[string]any{"extra": true})
	if !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
		t.Fatalf("typed input validation did not return an execution error: %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok || strings.TrimSpace(text.Text) == "" {
		t.Fatalf("validation error has no useful text: %+v", result)
	}
}

func TestEmbeddedLocalSchemasAreIndependent(t *testing.T) {
	raw := mustLoadSchema("settings_update.input.json")
	raw[0] = '!'
	if !json.Valid(mustLoadSchema("settings_update.input.json")) {
		t.Fatal("a caller changed the next registration's schema")
	}
}
