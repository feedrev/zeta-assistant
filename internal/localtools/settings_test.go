package localtools

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func resultSettings(t *testing.T, result *mcp.CallToolResult) config.SettingsInfo {
	t.Helper()
	var settings config.SettingsInfo
	if err := json.Unmarshal(successJSON(t, result), &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestSettingsSchemas(t *testing.T) {
	ctx, session, _ := configToolSession(t, RegisterSettings)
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
	ctx, session, store := configToolSession(t, RegisterSettings)
	project, err := store.CreateProject(ctx, "settings")
	if err != nil {
		t.Fatal(err)
	}
	initial := call(t, ctx, session, "settings_get", nil)
	if got := string(successJSON(t, initial)); got != `{"currentHost":null,"username":null}` {
		t.Fatalf("initial settings must include explicit nulls: %s", got)
	}
	first, err := store.AddHost(ctx, "qa", "https://qa.example.test/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.AddHost(ctx, "other", "https://other.example.test/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	firstContext := &config.HostContext{ID: first.ID, Alias: first.Alias, BaseURL: first.BaseURL, ProjectID: first.ProjectID, ProjectName: first.ProjectName}
	secondContext := &config.HostContext{ID: second.ID, Alias: second.Alias, BaseURL: second.BaseURL, ProjectID: second.ProjectID, ProjectName: second.ProjectName}
	for _, tt := range []struct {
		name      string
		arguments map[string]any
		want      config.SettingsInfo
	}{
		{"both fields", map[string]any{"username": "fed", "currentHost": "qa"}, config.SettingsInfo{Username: new("fed"), CurrentHost: firstContext}},
		{"username only", map[string]any{"username": "другое имя"}, config.SettingsInfo{Username: new("другое имя"), CurrentHost: firstContext}},
		{"host only", map[string]any{"currentHost": "other"}, config.SettingsInfo{Username: new("другое имя"), CurrentHost: secondContext}},
		{"empty object", map[string]any{}, config.SettingsInfo{Username: new("другое имя"), CurrentHost: secondContext}},
		{"omitted arguments", nil, config.SettingsInfo{Username: new("другое имя"), CurrentHost: secondContext}},
		{"clear username", map[string]any{"username": nil}, config.SettingsInfo{CurrentHost: secondContext}},
		{"restore username", map[string]any{"username": "user.name"}, config.SettingsInfo{Username: new("user.name"), CurrentHost: secondContext}},
		{"clear host", map[string]any{"currentHost": nil}, config.SettingsInfo{Username: new("user.name")}},
		{"clear both", map[string]any{"username": nil, "currentHost": nil}, config.SettingsInfo{}},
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
	if _, err := store.RenameHost(ctx, "qa", "renamed"); err != nil {
		t.Fatal(err)
	}
	selected := resultSettings(t, call(t, ctx, session, "settings_get", nil)).CurrentHost
	if selected == nil || selected.ID != first.ID || selected.Alias != "renamed" {
		t.Fatalf("settings lost the selected registration on rename: %+v", selected)
	}
}

func TestSettingsMCPRejectsInvalidUpdates(t *testing.T) {
	ctx, session, store := configToolSession(t, RegisterSettings)
	project, err := store.CreateProject(ctx, "settings")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddHost(ctx, "qa", "https://qa.example.test/__zeta/api", project.ID); err != nil {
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

func TestSettingsMCPStorageErrors(t *testing.T) {
	ctx, session, _ := configToolSession(t, RegisterSettings)
	breakConfig(t)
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
			t.Fatalf("storage error was masked: %+v", result)
		}
	}
}
