package remotetools

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/localdb"
	"zeta-assistant/internal/localtools"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	filesScenarioTree = `{"entries":[{"name":"группа #?&+%2F","type":"directory","children":[{"name":"демо","type":"directory","children":[{"name":"mappings","type":"directory","children":[{"name":"мой файл.json","type":"file"}],"isScenario":false}],"isScenario":true},{"name":"empty","type":"directory","children":[],"isScenario":false}],"isScenario":false},{"name":"CON:reply\\name.","type":"file"}],"future":{"integer":9007199254740993,"null":null}}`
	filesResponseTree = `{"entries":[{"name":"ответы #?&+%2F","type":"directory","children":[{"name":"вложенный","type":"directory","children":[{"name":"мой файл.txt","type":"file"}],"isScenario":false}],"isScenario":false},{"name":"reply.txt","type":"file"}]}`
)

// Сравниваем значения JSON, а не экранирование, сохраняя точность чисел
// и различие между отсутствующим полем и явным null.
func sameFilesJSON(t *testing.T, actual json.RawMessage, expected string) bool {
	t.Helper()
	var got, want any
	decoder := json.NewDecoder(bytes.NewReader(actual))
	decoder.UseNumber()
	if err := decoder.Decode(&got); err != nil {
		t.Fatal(err)
	}
	decoder = json.NewDecoder(strings.NewReader(expected))
	decoder.UseNumber()
	if err := decoder.Decode(&want); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(got, want)
}

func filesSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB) {
	t.Helper()
	client := api.NewClient()
	t.Cleanup(client.Close)
	return toolSession(t, func(server *mcp.Server, db *sql.DB) {
		localtools.RegisterHosts(server, db)
		localtools.RegisterSettings(server, db)
		RegisterScenarios(server, db, client)
		RegisterScenarioFilesTree(server, db, client)
		RegisterResponseFilesTree(server, db, client)
	})
}

func treeToolName(area string) string {
	switch area {
	case "scenarios":
		return "scenario_files_tree"
	case "responses":
		return "response_files_tree"
	default:
		panic("unknown test operation: " + area)
	}
}

func TestFilesTreeSchemaAndLocalErrors(t *testing.T) {
	ctx, session, db := filesSession(t)
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 9 {
		t.Fatalf("missing new or existing tools: %+v", tools)
	}
	registered := map[string]*mcp.Tool{}
	for _, tool := range tools.Tools {
		registered[tool.Name] = tool
	}
	if registered["files_tree"] != nil {
		t.Fatal("old files_tree tool is still registered")
	}

	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"entries":[]}`)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, db, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"scenario_files_tree", "response_files_tree"} {
		tool := registered[name]
		if tool == nil {
			t.Fatalf("missing tool %s", name)
		}
		schema := tool.InputSchema.(map[string]any)
		properties := schema["properties"].(map[string]any)
		host := properties["host"].(map[string]any)
		if schema["additionalProperties"] != false || len(properties) != 1 || host["type"] != "string" ||
			schema["required"] != nil || tool.OutputSchema == nil ||
			tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Fatalf("unexpected schema: %+v", tool)
		}
		resolveToolSchema(t, tool.InputSchema)
		resolveToolSchema(t, tool.OutputSchema)
		for _, args := range []map[string]any{
			{"area": "scenarios"},
			{"area": "responses"},
			{"path": ""},
			{"scope": "demo"},
			{"host": nil},
			{"host": 1},
			{"host": ""},
			{"host": " "},
			{"headers": map[string]any{}},
			{"host": "qa", "extra": true},
		} {
			result := call(t, ctx, session, name, args)
			envelope := scenarioEnvelope(t, result)
			if !result.IsError || envelope.AdapterError == nil || envelope.AdapterError.Code != "INVALID_ARGUMENT" ||
				envelope.Host != nil || envelope.HTTPStatus != nil || string(envelope.Data) != "null" {
				t.Fatalf("%s(%v): %+v", name, args, envelope)
			}
		}
		for _, raw := range []json.RawMessage{json.RawMessage("[]"), json.RawMessage("null")} {
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: raw})
			if err != nil {
				t.Fatal(err)
			}
			if envelope := scenarioEnvelope(t, result); envelope.AdapterError == nil || envelope.AdapterError.Code != "INVALID_ARGUMENT" {
				t.Fatalf("invalid root accepted: %+v", envelope)
			}
		}
		for _, args := range []map[string]any{nil, {}, {"host": "missing"}} {
			want := "NO_CURRENT_HOST"
			if args != nil && args["host"] != nil {
				want = "HOST_NOT_FOUND"
			}
			result := call(t, ctx, session, name, args)
			envelope := scenarioEnvelope(t, result)
			if !result.IsError || envelope.Host != nil || envelope.HTTPStatus != nil || string(envelope.Data) != "null" ||
				envelope.AdapterError == nil || envelope.AdapterError.Code != want {
				t.Fatalf("host failure lost context: %+v; want %s", envelope, want)
			}
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("local errors made %d HTTP calls", calls.Load())
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"scenario_files_tree", "response_files_tree"} {
		envelope := scenarioEnvelope(t, call(t, ctx, session, name, map[string]any{"host": "qa"}))
		if envelope.AdapterError == nil || envelope.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 {
			t.Fatalf("database failure lost or caused HTTP: %+v", envelope)
		}
	}
}

func TestFilesTreeMCPPreservesBothAreas(t *testing.T) {
	ctx, session, db := filesSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" || r.URL.RawQuery != "" || r.ContentLength > 0 {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		switch r.URL.Path {
		case "/__admin/zeta/api/files/scenarios", "/__zeta/api/files/scenarios":
			fmt.Fprint(w, filesScenarioTree)
		case "/__admin/zeta/api/files/responses", "/__zeta/api/files/responses":
			fmt.Fprint(w, filesResponseTree)
		case "/__admin/zeta/api/scenarios":
			fmt.Fprint(w, scenarioState)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer endpoint.Close()
	project, err := localdb.CreateProject(ctx, db, "trees")
	if err != nil {
		t.Fatal(err)
	}
	for alias, prefix := range map[string]string{"admin": "/__admin/zeta/api", "public": "/__zeta/api/"} {
		result := call(t, ctx, session, "host_add", map[string]any{"projectId": project.ID, "alias": alias, "baseUrl": endpoint.URL + prefix})
		if result.IsError {
			t.Fatalf("existing host registration failed: %+v", result)
		}
	}
	if result := call(t, ctx, session, "settings_update", map[string]any{"currentHost": "admin"}); result.IsError {
		t.Fatalf("existing settings update failed: %+v", result)
	}
	for _, area := range []string{"scenarios", "responses"} {
		body := filesScenarioTree
		if area == "responses" {
			body = filesResponseTree
		}
		for _, tt := range []struct {
			args  map[string]any
			alias string
		}{
			{nil, "admin"},
			{map[string]any{}, "admin"},
			{map[string]any{"host": "public"}, "public"},
		} {
			before := calls.Load()
			params := &mcp.CallToolParams{Name: treeToolName(area)}
			if tt.args != nil {
				params.Arguments = tt.args
			}
			result, err := session.CallTool(ctx, params)
			if err != nil {
				t.Fatal(err)
			}
			envelope := scenarioEnvelope(t, result)
			if result.IsError || envelope.Host == nil || *envelope.Host != tt.alias || envelope.HTTPStatus == nil || *envelope.HTTPStatus != 200 ||
				envelope.Outcome != "success" || envelope.AdapterError != nil || !sameFilesJSON(t, envelope.Data, body) || calls.Load() != before+1 {
				t.Fatalf("tree changed or extra HTTP request: %+v; calls=%d", envelope, calls.Load())
			}
		}
	}
	settings, err := localdb.GetSettings(ctx, db)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "admin" {
		t.Fatalf("explicit tree host changed settings: %+v, %v", settings, err)
	}
	before := calls.Load()
	existing := scenarioEnvelope(t, call(t, ctx, session, "scenarios_list", nil))
	if existing.Outcome != "success" || string(existing.Data) != scenarioState || calls.Load() != before+1 {
		t.Fatalf("scenarios_list regressed: %+v", existing)
	}
}

func TestFilesTreeMCPHTTPFailures(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		for _, tt := range []struct {
			status     int
			body, code string
		}{
			{200, `{"entries":[]}`, ""},
			{400, `{"error":{"code":"NOT_DIRECTORY","message":"not a directory"}}`, ""},
			{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, ""},
			{404, `{"error":{"code":"NOT_FOUND","message":"missing"}}`, ""},
			{500, `{"error":{"code":"IO_ERROR","message":"failed"},"state":{"activeScenario":null},"saved":false,"precise":9007199254740993}`, ""},
			{202, `{"entries":[]}`, "UNEXPECTED_HTTP_STATUS"},
			{200, "{", "INVALID_HTTP_RESPONSE"},
		} {
			t.Run(fmt.Sprint(area, tt.status, tt.code), func(t *testing.T) {
				ctx, session, db := filesSession(t)
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(tt.status)
					fmt.Fprint(w, tt.body)
				}))
				defer endpoint.Close()
				if _, err := addFixtureHost(ctx, db, "qa", endpoint.URL+"/__zeta/api"); err != nil {
					t.Fatal(err)
				}
				result := call(t, ctx, session, treeToolName(area), map[string]any{"host": "qa"})
				envelope := scenarioEnvelope(t, result)
				if result.IsError != (tt.status != 200 || tt.code != "") || envelope.Host == nil || *envelope.Host != "qa" ||
					envelope.HTTPStatus == nil || *envelope.HTTPStatus != tt.status {
					t.Fatalf("HTTP context changed: %+v", envelope)
				}
				if tt.body != "{" && !sameFilesJSON(t, envelope.Data, tt.body) {
					t.Fatalf("original API response changed: %s", envelope.Data)
				}
				if tt.code == "" && envelope.AdapterError != nil || tt.code != "" && (envelope.AdapterError == nil || envelope.AdapterError.Code != tt.code) {
					t.Fatalf("adapter error changed: %+v", envelope)
				}
			})
		}
	}
}

func TestFilesTreeHostSnapshotAndSQLiteIsFree(t *testing.T) {
	ctx, session, db := filesSession(t)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	var released atomic.Bool
	defer func() {
		if !released.Swap(true) {
			close(release)
		}
	}()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/__admin/zeta/api/files/responses" {
			t.Errorf("unexpected first path: %s", r.URL.Path)
		}
		entered <- struct{}{}
		<-release
		fmt.Fprint(w, filesResponseTree)
	}))
	t.Cleanup(first.Close)
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("in-flight tree used a newly selected host")
		fmt.Fprint(w, `{"entries":[]}`)
	}))
	t.Cleanup(second.Close)
	for alias, url := range map[string]string{"first": first.URL + "/__admin/zeta/api", "second": second.URL + "/__zeta/api"} {
		if _, err := addFixtureHost(ctx, db, alias, url); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: new("first")}); err != nil {
		t.Fatal(err)
	}
	type reply struct {
		result *mcp.CallToolResult
		err    error
	}
	replies := make(chan reply, 1)
	go func() {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "response_files_tree"})
		replies <- reply{result, err}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("tree request did not start")
	}
	updateCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := localdb.UpdateSettings(updateCtx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: new("second")}); err != nil {
		t.Fatalf("SQLite was held during HTTP: %v", err)
	}
	released.Store(true)
	close(release)
	select {
	case reply := <-replies:
		if reply.err != nil {
			t.Fatal(reply.err)
		}
		envelope := scenarioEnvelope(t, reply.result)
		if envelope.Host == nil || *envelope.Host != "first" || envelope.Outcome != "success" || !sameFilesJSON(t, envelope.Data, filesResponseTree) {
			t.Fatalf("host snapshot or response changed: %+v", envelope)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestFilesTreeMCPBodyLimit(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		t.Run(area, func(t *testing.T) {
			ctx, session, db := filesSession(t)
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", fmt.Sprint(api.MaxBodyBytes+1))
				fmt.Fprint(w, strings.Repeat("x", 1024))
			}))
			defer endpoint.Close()
			if _, err := addFixtureHost(ctx, db, "qa", endpoint.URL+"/__zeta/api"); err != nil {
				t.Fatal(err)
			}
			envelope := scenarioEnvelope(t, call(t, ctx, session, treeToolName(area), map[string]any{"host": "qa"}))
			if envelope.AdapterError == nil || envelope.AdapterError.Code != "RESPONSE_TOO_LARGE" ||
				envelope.Host == nil || *envelope.Host != "qa" || envelope.HTTPStatus == nil || *envelope.HTTPStatus != 200 || string(envelope.Data) != "null" {
				t.Fatalf("body limit lost envelope: %+v", envelope)
			}
		})
	}
}
