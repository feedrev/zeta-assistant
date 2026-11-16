package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zeta-assistant/internal/config"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestStdioIntegration проверяет настоящий исполняемый файл.
// Готовая сборка позволяет запускать тест под Windows без установленного Go.
// При её отсутствии сборка всегда выполняется без доступа к сети.
func TestStdioIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	binary := stdioTestBinary(t, ctx)
	dataDir := t.TempDir()
	t.Setenv("ZCODE_PLUGIN_DATA", dataDir)
	var requests atomic.Int64
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("unexpected mutation in read-only stdio fixture: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Accept") != "application/json" || r.Header.Get("Content-Type") != "" || r.Header.Get("X-Zeta-Request") != "" {
			t.Errorf("read headers: %v", r.Header)
		}
		for name := range r.Header {
			if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
				t.Errorf("unexpected browser header: %s", name)
			}
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 {
			t.Errorf("unexpected request body: %q, %v", body, err)
		}
		endpoint := ""
		for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api"} {
			if strings.HasPrefix(r.URL.Path, prefix+"/") {
				endpoint = strings.TrimPrefix(r.URL.Path, prefix)
				break
			}
		}
		reply := ""
		query := url.Values{}
		switch endpoint {
		case "/scenarios":
			reply = `{"scenarios":["demo"],"activeScenario":null,"installedMappings":[],"cleanupRequired":false}`
		case "/files/scenarios", "/files/responses":
			reply = `{"entries":[]}`
		case "/files/scenarios/content":
			query.Set("path", "demo/mappings/a.json")
			reply = `{"content":"scenario text"}`
		case "/files/responses/content":
			query.Set("path", "shared/ответ %2F + & #.txt")
			reply = `{"content":"response text"}`
		case "/requests":
			query.Set("unmatched", "true")
			query.Set("limit", "1")
			query.Set("offset", "0")
			reply = `{"requests":[],"hasMore":false,"total":0,"limit":1,"offset":0,"scenarios":[]}`
		case "/requests/22222222-2222-4222-8222-222222222222":
			reply = `{"id":"22222222-2222-4222-8222-222222222222","timestamp":"2026-10-25T10:00:00Z","noScenario":true,"matched":false,"request":{"timestamp":"2026-10-25T10:00:00Z","headers":{}},"response":{}}`
		default:
			t.Errorf("unexpected endpoint: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.RawQuery != query.Encode() {
			t.Errorf("query changed: %s, want %s", r.URL.RawQuery, query.Encode())
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, reply)
	}))
	defer fixture.Close()

	session, closeSession := startStdioSession(t, ctx, binary, dataDir)
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	expectedNames := []string{
		"projects_list", "project_create", "project_rename",

		"ping", "host_add", "hosts_list", "host_rename",
		"settings_get", "settings_update", "host_set_project", "host_update_url", "host_remove",
		"scenarios_list", "scenario_activate", "scenario_stop",
		"scenario_files_tree", "response_files_tree", "file_read",
		"response_file_write", "scenario_file_write",
		"object_create", "object_rename", "object_delete",
		"journal_clear", "journal_list", "journal_get",
	}
	if len(listed.Tools) != len(expectedNames) {
		t.Fatalf("ListTools count=%d, want %d", len(listed.Tools), len(expectedNames))
	}
	inputs := map[string]*jsonschema.Resolved{}
	outputs := map[string]*jsonschema.Resolved{}
	for _, tool := range listed.Tools {
		if inputs[tool.Name] != nil {
			t.Fatalf("duplicate tool %s", tool.Name)
		}
		inputs[tool.Name] = resolveStdioSchema(t, tool.InputSchema)
		outputs[tool.Name] = resolveStdioSchema(t, tool.OutputSchema)
	}
	for _, name := range expectedNames {
		if inputs[name] == nil || outputs[name] == nil {
			t.Fatalf("missing expected tool %s", name)
		}
	}

	for _, name := range []string{"index_find", "index_put", "index_remove", "knowledge_find", "knowledge_put", "knowledge_remove"} {
		if inputs[name] != nil {
			t.Fatalf("obsolete tool published: %s", name)
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err == nil {
			t.Fatalf("obsolete tool callable: %s result=%+v", name, result)
		}
		if !strings.Contains(err.Error(), "unknown tool") || !strings.Contains(err.Error(), name) {
			t.Fatalf("unexpected obsolete-tool error %s: %v", name, err)
		}
	}
	call := stdioToolCaller(t, ctx, session, inputs, outputs)
	if ping := call("ping", nil, false); ping["status"] != "ok" {
		t.Fatalf("ping: %v", ping)
	}
	if hosts := call("hosts_list", nil, false)["hosts"].([]any); len(hosts) != 0 {
		t.Fatalf("fresh JSON unexpectedly populated: %v", hosts)
	}
	initial := call("settings_get", nil, false)
	if initial["currentHost"] != nil || initial["username"] != nil {
		t.Fatalf("fresh settings: %v", initial)
	}
	emptyProjects := call("projects_list", nil, false)
	if len(emptyProjects["projects"].([]any)) != 0 {
		t.Fatalf("fresh projects: %v", emptyProjects)
	}
	project := call("project_create", map[string]any{"name": "stdio project"}, false)["project"].(map[string]any)
	projectID := project["id"]
	call("project_rename", map[string]any{"projectId": projectID, "newName": "проект"}, false)
	first := call("host_add", map[string]any{"projectId": projectID, "alias": "regression", "baseUrl": fixture.URL + "/__zeta/api"}, false)["host"].(map[string]any)
	alternate := call("host_add", map[string]any{"projectId": projectID, "alias": "regression-alt", "baseUrl": fixture.URL + "/__admin/zeta/api"}, false)["host"].(map[string]any)
	call("settings_update", map[string]any{"username": "регрессия", "currentHost": "regression"}, false)
	renamed := call("host_rename", map[string]any{"alias": "regression", "newAlias": "регрессия-current"}, false)["host"].(map[string]any)
	if renamed["id"] != first["id"] || renamed["current"] != true {
		t.Fatalf("rename lost ID/current: %v", renamed)
	}
	hosts := call("hosts_list", nil, false)["hosts"].([]any)
	if len(hosts) != 2 || hosts[0].(map[string]any)["alias"] != "регрессия-current" {
		t.Fatalf("registered hosts: %v", hosts)
	}
	groups := call("projects_list", nil, false)
	if len(groups["projects"].([]any)) != 1 {
		t.Fatalf("project grouping: %v", groups)
	}
	if first["projectId"] != projectID || first["projectName"] != "проект" || renamed["projectId"] != projectID {
		t.Fatalf("host project metadata: %v / %v", first, renamed)
	}
	otherProject := call("project_create", map[string]any{"name": "second project"}, false)["project"].(map[string]any)
	for _, id := range []any{projectID, otherProject["id"], otherProject["id"]} {
		assigned := call("host_set_project", map[string]any{"alias": "регрессия-current", "projectId": id}, false)["host"].(map[string]any)
		if assigned["id"] != first["id"] || assigned["alias"] != renamed["alias"] || assigned["baseUrl"] != first["baseUrl"] || assigned["current"] != true || assigned["projectId"] != id {
			t.Fatalf("set project changed host identity/selection: %v", assigned)
		}
	}
	currentProject := call("settings_get", nil, false)["currentHost"].(map[string]any)
	if currentProject["id"] != first["id"] || currentProject["projectId"] != otherProject["id"] {
		t.Fatalf("set project settings: %v", currentProject)
	}
	groups = call("projects_list", nil, false)
	if len(groups["projects"].([]any)) != 2 {
		t.Fatalf("updated project groups: %v", groups)
	}

	if requests.Load() != 0 {
		t.Fatal("local MCP operations contacted HTTP")
	}
	reads := []struct {
		name string
		args map[string]any
	}{
		{"scenarios_list", nil},
		{"scenario_files_tree", nil},
		{"response_files_tree", nil},
		{"file_read", map[string]any{"area": "scenarios", "path": "demo/mappings/a.json"}},
		{"file_read", map[string]any{"area": "responses", "path": "shared/ответ %2F + & #.txt"}},
		{"journal_list", map[string]any{"unmatched": true, "limit": 1, "offset": 0}},
		{"journal_get", map[string]any{"id": "22222222-2222-4222-8222-222222222222"}},
	}
	for _, alias := range []string{"", "regression-alt"} {
		wantAlias := alias
		if alias == "" {
			wantAlias = "регрессия-current"
		}
		for _, read := range reads {
			args := map[string]any{}
			for key, value := range read.args {
				args[key] = value
			}
			if alias != "" {
				args["host"] = alias
			}
			before := requests.Load()
			envelope := call(read.name, args, false)
			if envelope["host"] != wantAlias || envelope["httpStatus"] != float64(200) || envelope["outcome"] != "success" || envelope["adapterError"] != nil || requests.Load() != before+1 {
				t.Fatalf("%s envelope/request count: %v", read.name, envelope)
			}
		}
	}
	// Мутации проверяются только на ошибках локальной валидации.
	// Изменяющие HTTP-запросы не отправляются даже тестовому серверу.
	for _, name := range []string{
		"response_file_write", "scenario_file_write",
		"object_create", "object_rename", "object_delete",
		"scenario_activate", "scenario_stop", "journal_clear",
	} {
		envelope := call(name, map[string]any{"unexpected": true}, true)
		adapter := envelope["adapterError"].(map[string]any)
		if envelope["host"] != nil || envelope["httpStatus"] != nil || envelope["outcome"] != "error" || envelope["data"] != nil || adapter["code"] != "INVALID_ARGUMENT" {
			t.Fatalf("%s local error: %v", name, envelope)
		}
	}
	if requests.Load() != 14 {
		t.Fatalf("extra HTTP requests: %d, want 14", requests.Load())
	}
	current := call("settings_get", nil, false)
	if current["username"] != "регрессия" || current["currentHost"].(map[string]any)["alias"] != "регрессия-current" {
		t.Fatalf("explicit host changed global settings: %v", current)
	}
	// Меняем выбранную и невыбранную регистрации после HTTP-проверок,
	// чтобы последующие запросы случайно не ушли на новый URL.
	changedURL := fixture.URL + "/changed/%61/__zeta/api/"
	for _, alias := range []string{"регрессия-current", "regression-alt", "регрессия-current"} {
		updated := call("host_update_url", map[string]any{"alias": alias, "baseUrl": changedURL}, false)
		host := updated["host"].(map[string]any)
		expectedID, expectedProject := first["id"], otherProject["id"]
		if alias == "regression-alt" {
			expectedID = alternate["id"]
			expectedProject = projectID
		}
		if len(host) != 5 || host["id"] != expectedID || host["alias"] != alias || host["baseUrl"] != changedURL || host["projectId"] != expectedProject {
			t.Fatalf("stdio URL update: %v", updated)
		}
	}
	const largeURLProjectID = int64(9007199254740993)
	const largeURLHostID = int64(9223372036854775807)

	store, err := config.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(ctx, func(c *config.Config) error {
		c.Projects = append(c.Projects, config.Project{ID: largeURLProjectID, Name: "Large URL"})
		c.Hosts = append(c.Hosts, config.Host{ID: largeURLHostID, ProjectID: largeURLProjectID, Alias: "large-url", BaseURL: fixture.URL + "/__zeta/api"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	precise, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "host_update_url", Arguments: map[string]any{"alias": "large-url", "baseUrl": changedURL}})
	if err != nil || precise == nil || precise.IsError || precise.StructuredContent == nil || len(precise.Content) != 1 {
		t.Fatalf("stdio exact URL update: %+v %v", precise, err)
	}
	if err := outputs["host_update_url"].Validate(precise.StructuredContent); err != nil {
		t.Fatal(err)
	}
	var exactURL struct{ Host config.HostContext }
	if err := json.Unmarshal([]byte(precise.Content[0].(*mcp.TextContent).Text), &exactURL); err != nil {
		t.Fatal(err)
	}
	if exactURL.Host.ID != largeURLHostID || exactURL.Host.ProjectID != largeURLProjectID || exactURL.Host.BaseURL != changedURL {
		t.Fatalf("stdio URL IDs rounded: %+v", exactURL)
	}
	for _, args := range []map[string]any{
		{"baseUrl": changedURL}, {"alias": "missing", "baseUrl": changedURL}, {"alias": "регрессия-current", "baseUrl": nil},
		{"alias": "регрессия-current", "baseUrl": changedURL, "host": "regression-alt"},
		{"alias": "регрессия-current", "baseUrl": changedURL + "?"},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "host_update_url", Arguments: args})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("stdio URL local error: %+v %v", result, err)
		}
	}
	afterURLSettings := call("settings_get", nil, false)
	expectedURLSettings := map[string]any{}
	for key, value := range current {
		expectedURLSettings[key] = value
	}
	expectedCurrent := map[string]any{}
	for key, value := range current["currentHost"].(map[string]any) {
		expectedCurrent[key] = value
	}
	expectedCurrent["baseUrl"] = changedURL
	expectedURLSettings["currentHost"] = expectedCurrent
	if !reflect.DeepEqual(afterURLSettings, expectedURLSettings) {
		t.Fatalf("URL update changed selection/profile: %v", afterURLSettings)
	}
	if requests.Load() != 14 {
		t.Fatalf("URL update caused HTTP requests: %d", requests.Load())
	}

	call("host_add", map[string]any{"projectId": projectID, "alias": "spare", "baseUrl": fixture.URL + "/__zeta/api"}, false)
	cleanHostRemoval := call("host_remove", map[string]any{"alias": "spare"}, false)
	if !reflect.DeepEqual(cleanHostRemoval, map[string]any{"removedHosts": float64(1), "currentHostCleared": false}) {
		t.Fatalf("stdio ordinary host removal: %v", cleanHostRemoval)
	}
	for _, tc := range []struct{ alias, message string }{
		{"spare", "host not found:"},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "host_remove", Arguments: map[string]any{"alias": tc.alias}})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("stdio host removal guard: %+v %v", result, err)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok || !strings.Contains(text.Text, tc.message) {
			t.Fatalf("wrong host removal guard/priority: %+v", result)
		}
	}
	removedCurrent := call("host_remove", map[string]any{"alias": "регрессия-current"}, false)
	if !reflect.DeepEqual(removedCurrent, map[string]any{"removedHosts": float64(1), "currentHostCleared": true}) {
		t.Fatalf("stdio current host removal: %v", removedCurrent)
	}
	afterCurrentRemoval := call("settings_get", nil, false)
	if afterCurrentRemoval["currentHost"] != nil || afterCurrentRemoval["username"] != "регрессия" {
		t.Fatalf("host removal changed profile or chose fallback: %v", afterCurrentRemoval)
	}
	removedOther := call("host_remove", map[string]any{"alias": "regression-alt"}, false)
	if !reflect.DeepEqual(removedOther, map[string]any{"removedHosts": float64(1), "currentHostCleared": false}) {
		t.Fatalf("stdio other host removal: %v", removedOther)
	}
	for _, args := range []map[string]any{{}, {"alias": nil}, {"alias": "large-url", "purgeLocal": nil}, {"alias": "large-url", "extra": true}, {"alias": "regression-alt", "purgeLocal": true}} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "host_remove", Arguments: args})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("stdio host removal local error: %+v %v", result, err)
		}
	}
	remainingURLHosts, err := store.ListHosts(ctx)
	if err != nil || len(remainingURLHosts) != 1 || remainingURLHosts[0].ID != largeURLHostID || remainingURLHosts[0].ProjectID != largeURLProjectID ||
		remainingURLHosts[0].Alias != "large-url" || remainingURLHosts[0].BaseURL != changedURL || remainingURLHosts[0].Current {
		t.Fatalf("stdio removal changed other registration: %+v %v", remainingURLHosts, err)
	}
	if requests.Load() != 14 {
		t.Fatalf("host removal caused HTTP requests: %d", requests.Load())
	}

	closeSession()
	if _, err := os.Lstat(filepath.Join(dataDir, "state.sqlite3")); !os.IsNotExist(err) {
		t.Fatalf("MCP created SQLite: %v", err)
	}
	t.Logf("stdio PASS: %d tools, %d schemas, all 26 tools called, %d fixture GETs, exit 0, empty stderr, no SQLite", len(listed.Tools), len(inputs)+len(outputs), requests.Load())
}
