package localtools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestProjectsMCPFlowAndValidation(t *testing.T) {
	ctx, session, store := configToolSession(t, func(server *mcp.Server, store *config.Store) {
		RegisterProjects(server, store)
		RegisterHosts(server, store)
		RegisterSettings(server, store)
	})
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer endpoint.Close()
	decode := func(name string, args map[string]any) map[string]any {
		t.Helper()
		var value map[string]any
		if err := json.Unmarshal(successJSON(t, call(t, ctx, session, name, args)), &value); err != nil {
			t.Fatal(err)
		}
		schema := resolvePublishedSchema(t, mustLoadSchema(name+".output.json"))
		if err := schema.Validate(value); err != nil {
			t.Fatalf("%s output schema: %v", name, err)
		}
		return value
	}
	initial := decode("projects_list", nil)
	if len(initial["projects"].([]any)) != 0 {
		t.Fatalf("empty projects: %v", initial)
	}
	project := decode("project_create", map[string]any{"name": strings.Repeat("😀", 128)})["project"].(map[string]any)
	id := project["id"]
	decode("project_create", map[string]any{"name": "Empty"})
	host := decode("host_add", map[string]any{"alias": "qa", "baseUrl": endpoint.URL + "/__zeta/api", "projectId": id})["host"].(map[string]any)
	if host["projectId"] != id || host["projectName"] != project["name"] || host["current"] != false {
		t.Fatalf("host: %v", host)
	}
	decode("settings_update", map[string]any{"currentHost": "qa"})
	decode("project_rename", map[string]any{"projectId": id, "newName": "Renamed"})
	decode("project_rename", map[string]any{"projectId": id, "newName": "Renamed"})
	settings := decode("settings_get", nil)
	current := settings["currentHost"].(map[string]any)
	if current["id"] != host["id"] || current["projectId"] != id || current["projectName"] != "Renamed" {
		t.Fatalf("settings: %v", settings)
	}
	renamed := decode("host_rename", map[string]any{"alias": "qa", "newAlias": "qa2"})["host"].(map[string]any)
	if renamed["id"] != host["id"] || renamed["projectId"] != id || renamed["projectName"] != "Renamed" || renamed["current"] != true {
		t.Fatalf("rename lost project/selection: %v", renamed)
	}
	listing := decode("projects_list", nil)
	groups := listing["projects"].([]any)
	if len(groups) != 2 || len(groups[0].(map[string]any)["hosts"].([]any)) != 1 || len(groups[1].(map[string]any)["hosts"].([]any)) != 0 {
		t.Fatalf("listing: %v", listing)
	}
	for _, tt := range []struct {
		name string
		args map[string]any
	}{
		{"project_create", nil},
		{"project_create", map[string]any{"name": nil}},
		{"project_create", map[string]any{"name": 1}},
		{"project_create", map[string]any{"name": " \u2003"}},
		{"project_create", map[string]any{"name": strings.Repeat("😀", 129)}},
		{"project_create", map[string]any{"name": "Renamed"}},
		{"project_create", map[string]any{"name": "X", "extra": true}},
		{"projects_list", map[string]any{"host": "qa"}},
		{"project_rename", map[string]any{"projectId": id, "newName": "Empty"}},
		{"project_rename", map[string]any{"projectId": 999, "newName": "X"}},
		{"project_rename", map[string]any{"projectId": 0, "newName": "X"}},
		{"project_rename", map[string]any{"projectId": 1.5, "newName": "X"}},
		{"project_rename", map[string]any{"projectId": id}},
		{"host_add", map[string]any{"alias": "bad", "baseUrl": endpoint.URL + "/__zeta/api"}},
		{"host_add", map[string]any{"alias": "bad", "baseUrl": endpoint.URL + "/__zeta/api", "projectId": nil}},
		{"host_add", map[string]any{"alias": "bad", "baseUrl": endpoint.URL + "/__zeta/api", "projectId": 0}},
		{"host_add", map[string]any{"alias": "bad", "baseUrl": endpoint.URL + "/__zeta/api", "projectId": 999}},
	} {
		result := call(t, ctx, session, tt.name, tt.args)
		if !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("expected local execution error %s(%v): %+v", tt.name, tt.args, result)
		}
		if content, ok := result.Content[0].(*mcp.TextContent); !ok || strings.TrimSpace(content.Text) == "" {
			t.Fatalf("missing error text: %+v", result)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("local operations called HTTP %d times", requests.Load())
	}
	settingsDB, err := store.GetSettings(ctx)
	if err != nil || settingsDB.CurrentHost.Alias != "qa2" {
		t.Fatalf("failed calls changed selection: %+v, %v", settingsDB, err)
	}
}
