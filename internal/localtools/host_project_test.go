package localtools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHostSetProjectMCP(t *testing.T) {
	ctx, session, _ := configToolSession(t, func(server *mcp.Server, store *config.Store) {
		RegisterProjects(server, store)
		RegisterHosts(server, store)
		RegisterSettings(server, store)
	})
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer endpoint.Close()
	for _, name := range []string{"First", "Second"} {
		successJSON(t, call(t, ctx, session, "project_create", map[string]any{"name": name}))
	}
	original := resultHost(t, call(t, ctx, session, "host_add", map[string]any{"alias": "qa", "baseUrl": endpoint.URL + "/__zeta/api", "projectId": 1}))
	successJSON(t, call(t, ctx, session, "settings_update", map[string]any{"username": "user", "currentHost": "qa"}))
	input := resolvePublishedSchema(t, mustLoadSchema("host_set_project.input.json"))
	output := resolvePublishedSchema(t, mustLoadSchema("host_set_project.output.json"))
	var previous any
	for _, id := range []int{1, 1, 2} {
		args := map[string]any{"alias": "qa", "projectId": id}
		if err := input.Validate(args); err != nil {
			t.Fatal(err)
		}
		var value map[string]any
		if err := json.Unmarshal(successJSON(t, call(t, ctx, session, "host_set_project", args)), &value); err != nil {
			t.Fatal(err)
		}
		if err := output.Validate(value); err != nil {
			t.Fatal(err)
		}
		host := value["host"].(map[string]any)
		if host["id"] != float64(original.ID) || host["alias"] != "qa" || host["baseUrl"] != endpoint.URL+"/__zeta/api" || host["current"] != true || host["projectId"] != float64(id) {
			t.Fatalf("host: %v", host)
		}
		if previous != nil && id == 1 && !reflect.DeepEqual(previous, value) {
			t.Fatalf("identical assignment changed result: %v / %v", previous, value)
		}
		previous = value
	}
	for _, args := range []map[string]any{
		nil,
		{},
		{"alias": "qa"},
		{"projectId": 1},
		{"alias": nil, "projectId": 1},
		{"alias": "", "projectId": 1},
		{"alias": " \u2003", "projectId": 1},
		{"alias": "qa", "projectId": nil},
		{"alias": "qa", "projectId": 0},
		{"alias": "qa", "projectId": -1},
		{"alias": "qa", "projectId": 1.5},
		{"alias": "qa", "projectId": "1"},
		{"alias": "qa", "projectId": 1, "host": "other"},
		{"alias": "qa", "projectId": 1, "extra": true},
		{"alias": "missing", "projectId": 1},
		{"alias": "qa", "projectId": 999},
	} {
		result := call(t, ctx, session, "host_set_project", args)
		if !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("expected local error for %v: %+v", args, result)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok || strings.TrimSpace(text.Text) == "" {
			t.Fatalf("missing error text: %+v", result)
		}
	}
	settings := resultSettings(t, call(t, ctx, session, "settings_get", nil))
	if *settings.Username != "user" || settings.CurrentHost.ID != original.ID || settings.CurrentHost.ProjectID != 2 || settings.CurrentHost.ProjectName != "Second" {
		t.Fatalf("settings changed: %+v", settings)
	}
	if requests.Load() != 0 {
		t.Fatalf("local assignment called HTTP %d times", requests.Load())
	}
	breakConfig(t)
	result := call(t, ctx, session, "host_set_project", map[string]any{"alias": "qa", "projectId": 1})
	if !result.IsError || result.StructuredContent != nil {
		t.Fatalf("storage failure hidden: %+v", result)
	}
}
