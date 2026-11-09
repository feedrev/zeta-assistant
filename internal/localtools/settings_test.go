package localtools

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"zeta-assistant/internal/localdb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func resultSettings(t *testing.T, result *mcp.CallToolResult) localdb.Settings {
	t.Helper()
	var settings localdb.Settings
	if err := json.Unmarshal(successJSON(t, result), &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestSettingsSchemas(t *testing.T) {
	ctx, session, _ := toolSession(t, RegisterSettings)
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 2 {
		t.Fatalf("unexpected tools: %+v", tools.Tools)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "settings_get" && tool.Name != "settings_update" {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		schema := tool.InputSchema.(map[string]any)
		required, _ := schema["required"].([]any)
		if schema["type"] != "object" || schema["additionalProperties"] != false || len(required) != 0 {
			t.Fatalf("unexpected input schema: %+v", schema)
		}
		properties, _ := schema["properties"].(map[string]any)
		if tool.Name == "settings_get" {
			if len(properties) != 0 {
				t.Fatalf("get accepts parameters: %+v", properties)
			}
		} else {
			if len(properties) != 2 {
				t.Fatalf("update properties: %+v", properties)
			}
			for _, name := range []string{"username", "currentHost"} {
				property := properties[name].(map[string]any)
				types := property["type"].([]any)
				if !reflect.DeepEqual(types, []any{"string", "null"}) {
					t.Fatalf("%s is not nullable string: %+v", name, property)
				}
				if _, hasDefault := property["default"]; hasDefault {
					t.Fatalf("%s default could erase omitted-field semantics", name)
				}
			}
		}
		output := tool.OutputSchema.(map[string]any)
		outputProperties := output["properties"].(map[string]any)
		if len(outputProperties) != 2 || outputProperties["username"] == nil || outputProperties["currentHost"] == nil {
			t.Fatalf("unexpected settings output: %+v", output)
		}
		var outputRequired []string
		for _, name := range output["required"].([]any) {
			outputRequired = append(outputRequired, name.(string))
		}
		sort.Strings(outputRequired)
		if !reflect.DeepEqual(outputRequired, []string{"currentHost", "username"}) {
			t.Fatalf("output fields must be present even when null: %+v", output)
		}
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint != (tool.Name == "settings_get") ||
			tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
			t.Fatalf("unexpected annotations: %+v", tool.Annotations)
		}
	}
}

func TestSettingsMCPPartialAndNull(t *testing.T) {
	ctx, session, db := toolSession(t, RegisterSettings)
	project, err := localdb.CreateProject(ctx, db, "settings")
	if err != nil {
		t.Fatal(err)
	}
	initial := call(t, ctx, session, "settings_get", nil)
	if got := string(successJSON(t, initial)); got != `{"currentHost":null,"username":null}` {
		t.Fatalf("initial settings must include explicit nulls: %s", got)
	}
	first, err := localdb.AddHost(ctx, db, "qa", "https://qa.example.test/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := localdb.AddHost(ctx, db, "other", "https://other.example.test/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	firstContext := &localdb.HostContext{ID: first.ID, Alias: first.Alias, BaseURL: first.BaseURL, ProjectID: first.ProjectID, ProjectName: first.ProjectName}
	secondContext := &localdb.HostContext{ID: second.ID, Alias: second.Alias, BaseURL: second.BaseURL, ProjectID: second.ProjectID, ProjectName: second.ProjectName}
	for _, tt := range []struct {
		name      string
		arguments map[string]any
		want      localdb.Settings
	}{
		{"both fields", map[string]any{"username": "fed", "currentHost": "qa"}, localdb.Settings{Username: new("fed"), CurrentHost: firstContext}},
		{"username only", map[string]any{"username": "другое имя"}, localdb.Settings{Username: new("другое имя"), CurrentHost: firstContext}},
		{"host only", map[string]any{"currentHost": "other"}, localdb.Settings{Username: new("другое имя"), CurrentHost: secondContext}},
		{"empty object", map[string]any{}, localdb.Settings{Username: new("другое имя"), CurrentHost: secondContext}},
		{"omitted arguments", nil, localdb.Settings{Username: new("другое имя"), CurrentHost: secondContext}},
		{"clear username", map[string]any{"username": nil}, localdb.Settings{CurrentHost: secondContext}},
		{"restore username", map[string]any{"username": "user.name"}, localdb.Settings{Username: new("user.name"), CurrentHost: secondContext}},
		{"clear host", map[string]any{"currentHost": nil}, localdb.Settings{Username: new("user.name")}},
		{"clear both", map[string]any{"username": nil, "currentHost": nil}, localdb.Settings{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := resultSettings(t, call(t, ctx, session, "settings_update", tt.arguments))
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("update result = %+v; want %+v", got, tt.want)
			}
			got = resultSettings(t, call(t, ctx, session, "settings_get", nil))
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("saved settings = %+v; want %+v", got, tt.want)
			}
		})
	}

	resultSettings(t, call(t, ctx, session, "settings_update", map[string]any{"currentHost": "qa"}))
	if _, err := localdb.RenameHost(ctx, db, "qa", "renamed"); err != nil {
		t.Fatal(err)
	}
	selected := resultSettings(t, call(t, ctx, session, "settings_get", nil)).CurrentHost
	if selected == nil || selected.ID != first.ID || selected.Alias != "renamed" {
		t.Fatalf("settings lost the selected registration on rename: %+v", selected)
	}
}

func TestSettingsMCPRejectsInvalidUpdates(t *testing.T) {
	ctx, session, db := toolSession(t, RegisterSettings)
	project, err := localdb.CreateProject(ctx, db, "settings")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := localdb.AddHost(ctx, db, "qa", "https://qa.example.test/__zeta/api", project.ID); err != nil {
		t.Fatal(err)
	}
	before := resultSettings(t, call(t, ctx, session, "settings_update", map[string]any{
		"username": "before", "currentHost": "qa",
	}))
	for _, arguments := range []map[string]any{
		{"unknown": true},
		{"username": 1},
		{"username": false},
		{"username": []any{}},
		{"currentHost": 1},
		{"currentHost": map[string]any{}},
		{"username": ""},
		{"username": "."},
		{"username": ".."},
		{"username": "a/b"},
		{"username": "a\\b"},
		{"username": "after", "currentHost": "missing"},
		{"username": "a/b", "currentHost": nil},
		{"username": nil, "currentHost": "missing"},
		{"currentHost": ""},
		{"currentHost": " "},
	} {
		result := call(t, ctx, session, "settings_update", arguments)
		if !result.IsError || result.StructuredContent != nil || len(result.Content) == 0 {
			t.Fatalf("invalid update %v returned success: %+v", arguments, result)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok || strings.TrimSpace(text.Text) == "" {
			t.Fatalf("invalid update has no error message: %+v", result)
		}
		after := resultSettings(t, call(t, ctx, session, "settings_get", nil))
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("invalid update %v changed settings: %+v", arguments, after)
		}
	}
	result := call(t, ctx, session, "settings_get", map[string]any{"username": "unexpected"})
	if !result.IsError {
		t.Fatalf("get accepted parameters: %+v", result)
	}
}

func TestSettingsMCPDatabaseErrors(t *testing.T) {
	ctx, session, db := toolSession(t, RegisterSettings)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name      string
		arguments map[string]any
	}{
		{"settings_get", nil},
		{"settings_update", map[string]any{}},
		{"settings_update", map[string]any{"username": "user"}},
		{"settings_update", map[string]any{"username": nil, "currentHost": nil}},
	} {
		result := call(t, ctx, session, tt.name, tt.arguments)
		if !result.IsError || result.StructuredContent != nil {
			t.Fatalf("database error was masked: %+v", result)
		}
	}
}
