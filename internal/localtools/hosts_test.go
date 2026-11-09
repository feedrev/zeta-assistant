package localtools

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"zeta-assistant/internal/localdb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func hostSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB) {
	t.Helper()
	ctx, session, db := toolSession(t, RegisterHosts)
	if _, err := localdb.CreateProject(ctx, db, "test"); err != nil {
		t.Fatal(err)
	}
	return ctx, session, db
}

func toolSession(t *testing.T, register func(*mcp.Server, *sql.DB)) (context.Context, *mcp.ClientSession, *sql.DB) {
	t.Helper()
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	db, err := localdb.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	server := mcp.NewServer(&mcp.Implementation{Name: "host-test", Version: "1"}, nil)
	register(server, db)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return ctx, session, db
}

func call(t *testing.T, ctx context.Context, session *mcp.ClientSession, name string, arguments map[string]any) *mcp.CallToolResult {
	t.Helper()
	if arguments == nil {
		arguments = map[string]any{}
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("%s protocol error: %v", name, err)
	}
	return result
}

func successJSON(t *testing.T, result *mcp.CallToolResult) []byte {
	t.Helper()
	if result.IsError || result.StructuredContent == nil {
		t.Fatalf("expected structured success, got %+v", result)
	}
	structured, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 1 {
		t.Fatalf("expected one text JSON fallback, got %+v", result.Content)
	}
	content, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected text content, got %T", result.Content[0])
	}
	var fallback any
	if err := json.Unmarshal([]byte(content.Text), &fallback); err != nil {
		t.Fatal(err)
	}
	normalized, err := json.Marshal(fallback)
	if err != nil || string(normalized) != string(structured) {
		t.Fatalf("text and structured outputs differ: %s / %s / %v", normalized, structured, err)
	}
	return structured
}

func resultHost(t *testing.T, result *mcp.CallToolResult) localdb.Host {
	t.Helper()
	var output hostOutput
	if err := json.Unmarshal(successJSON(t, result), &output); err != nil {
		t.Fatal(err)
	}
	return output.Host
}

func resultHosts(t *testing.T, result *mcp.CallToolResult) []localdb.Host {
	t.Helper()
	var output hostsOutput
	if err := json.Unmarshal(successJSON(t, result), &output); err != nil {
		t.Fatal(err)
	}
	return output.Hosts
}

func TestHostSchemas(t *testing.T) {
	ctx, session, _ := hostSession(t)
	response, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"host_add":         {"alias", "baseUrl", "projectId"},
		"hosts_list":       {},
		"host_rename":      {"alias", "newAlias"},
		"host_set_project": {"alias", "projectId"},
	}
	if len(response.Tools) != len(want) {
		t.Fatalf("unexpected tools: %+v", response.Tools)
	}
	for _, tool := range response.Tools {
		required, ok := want[tool.Name]
		if !ok {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		schema := tool.InputSchema.(map[string]any)
		if schema["type"] != "object" || schema["additionalProperties"] != false {
			t.Fatalf("%s input schema is not closed: %+v", tool.Name, schema)
		}
		properties, _ := schema["properties"].(map[string]any)
		if len(properties) != len(required) {
			t.Fatalf("%s properties: %+v", tool.Name, properties)
		}
		var got []string
		requiredFields, _ := schema["required"].([]any)
		for _, field := range requiredFields {
			got = append(got, field.(string))
			wantType := "string"
			if field == "projectId" {
				wantType = "integer"
			}
			if properties[field.(string)].(map[string]any)["type"] != wantType {
				t.Fatalf("%s field %v is not a string", tool.Name, field)
			}
		}
		sort.Strings(got)
		if len(got) != len(required) || (len(got) > 0 && !reflect.DeepEqual(got, required)) {
			t.Fatalf("%s required = %v; want %v", tool.Name, got, required)
		}
		output := tool.OutputSchema.(map[string]any)
		if output["type"] != "object" || output["properties"] == nil {
			t.Fatalf("%s output schema: %+v", tool.Name, output)
		}
		if tool.Annotations == nil || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
			t.Fatalf("%s lacks a closed-world annotation", tool.Name)
		}
		if tool.Annotations.ReadOnlyHint != (tool.Name == "hosts_list") {
			t.Fatalf("%s readOnlyHint = %v", tool.Name, tool.Annotations.ReadOnlyHint)
		}
	}
}

func TestHostMCPFlow(t *testing.T) {
	ctx, session, db := hostSession(t)
	hosts := resultHosts(t, call(t, ctx, session, "hosts_list", nil))
	if hosts == nil || len(hosts) != 0 {
		t.Fatalf("empty list = %+v; want []", hosts)
	}
	first := resultHost(t, call(t, ctx, session, "host_add", map[string]any{
		"alias": "qa", "projectId": 1, "baseUrl": "http://example.test/__admin/zeta/api",
	}))
	if first.ID <= 0 || first.Alias != "qa" || first.Current || first.BaseURL != "http://example.test/__admin/zeta/api" {
		t.Fatalf("added host = %+v", first)
	}
	if _, err := db.Exec("UPDATE settings SET current_host_id = ? WHERE id = 1", first.ID); err != nil {
		t.Fatal(err)
	}
	second := resultHost(t, call(t, ctx, session, "host_add", map[string]any{
		"alias": "other", "projectId": 1, "baseUrl": "https://example.test/__zeta/api/",
	}))
	renamed := resultHost(t, call(t, ctx, session, "host_rename", map[string]any{
		"alias": "qa", "newAlias": "новое имя",
	}))
	first.Alias, first.Current = "новое имя", true
	if !reflect.DeepEqual(renamed, first) || second.Current {
		t.Fatalf("selection/ID changed: %+v, %+v", renamed, second)
	}
	hosts = resultHosts(t, call(t, ctx, session, "hosts_list", map[string]any{}))
	if !reflect.DeepEqual(hosts, []localdb.Host{first, second}) {
		t.Fatalf("unexpected list: %+v", hosts)
	}
}

func TestHostMCPRejectsInvalidCalls(t *testing.T) {
	ctx, session, _ := hostSession(t)
	original := resultHost(t, call(t, ctx, session, "host_add", map[string]any{
		"alias": "qa", "projectId": 1, "baseUrl": "http://example.test/__admin/zeta/api",
	}))
	for _, tt := range []struct {
		name      string
		arguments map[string]any
	}{
		{"host_add", map[string]any{"alias": "qa", "projectId": 1, "baseUrl": original.BaseURL}},
		{"host_add", map[string]any{"alias": "missing-url"}},
		{"host_add", map[string]any{"alias": "bad", "projectId": 1, "baseUrl": original.BaseURL, "unknown": true}},
		{"host_add", map[string]any{"alias": nil, "projectId": 1, "baseUrl": original.BaseURL}},
		{"host_add", map[string]any{"alias": 12, "projectId": 1, "baseUrl": original.BaseURL}},
		{"host_add", map[string]any{"alias": " ", "projectId": 1, "baseUrl": original.BaseURL}},
		{"host_add", map[string]any{"alias": "bad-url", "projectId": 1, "baseUrl": "https://example.test"}},
		{"host_add", map[string]any{"alias": "bad-url", "projectId": 1, "baseUrl": original.BaseURL + "?token=x"}},
		{"hosts_list", map[string]any{"host": "qa"}},
		{"host_rename", map[string]any{"alias": "missing", "newAlias": "new"}},
		{"host_rename", map[string]any{"alias": "qa"}},
		{"host_rename", map[string]any{"alias": "qa", "newAlias": ""}},
		{"host_rename", map[string]any{"alias": "qa", "newAlias": "new", "projectId": 1, "baseUrl": original.BaseURL}},
	} {
		result := call(t, ctx, session, tt.name, tt.arguments)
		if !result.IsError || len(result.Content) == 0 || result.StructuredContent != nil {
			t.Fatalf("%s(%v): expected execution error, got %+v", tt.name, tt.arguments, result)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok || strings.TrimSpace(text.Text) == "" {
			t.Fatalf("error has no useful text: %+v", result)
		}
	}
	hosts := resultHosts(t, call(t, ctx, session, "hosts_list", nil))
	if !reflect.DeepEqual(hosts, []localdb.Host{original}) {
		t.Fatalf("invalid calls changed hosts: %+v", hosts)
	}
}

func TestHostMCPDatabaseFailure(t *testing.T) {
	ctx, session, db := hostSession(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for name, arguments := range map[string]map[string]any{
		"host_add":    {"alias": "qa", "projectId": 1, "baseUrl": "http://example.test/__admin/zeta/api"},
		"hosts_list":  {},
		"host_rename": {"alias": "qa", "newAlias": "new"},
	} {
		result := call(t, ctx, session, name, arguments)
		if !result.IsError || result.StructuredContent != nil {
			t.Fatalf("%s masked a database error: %+v", name, result)
		}
	}
}
