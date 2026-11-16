package remotetools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"
	"zeta-assistant/internal/localtools"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func objectDeleteSession(t *testing.T) (context.Context, *mcp.ClientSession, *config.Store) {
	t.Helper()
	client := api.NewClient()
	t.Cleanup(client.Close)
	return toolSession(t, func(server *mcp.Server, store *config.Store) {
		localtools.RegisterPing(server)
		localtools.RegisterHosts(server, store)
		localtools.RegisterSettings(server, store)
		RegisterScenarios(server, store, client)
		RegisterScenarioFilesTree(server, store, client)
		RegisterResponseFilesTree(server, store, client)
		RegisterFileRead(server, store, client)
		RegisterResponseFileWrite(server, store, client)
		RegisterScenarioFileWrite(server, store, client)
		RegisterObjectCreate(server, store, client)
		RegisterObjectRename(server, store, client)
		RegisterObjectDelete(server, store, client)
	})
}

func deleteErrorData(code string, deleted, started *bool) string {
	message := "failed"
	if code == "REQUEST_ORIGIN_DENIED" {
		message = "Request origin is not permitted"
	}
	if deleted == nil {
		return fmt.Sprintf(`{"error":{"code":%q,"message":%q}}`, code, message)
	}
	return fmt.Sprintf(`{"deleted":%t,"deletionStarted":%t,"path":"group/исходный %%2F + & #.json","error":{"code":%q,"message":%q},"state":{"activeScenario":null,"installedMappings":[{"id":"11111111-1111-4111-8111-111111111111","sourcePath":"group/исходный %%2F + & #.json"}],"cleanupRequired":true}}`, *deleted, *started, code, message)
}

func TestObjectDeletePublishedSchemas(t *testing.T) {
	ctx, session, _ := objectDeleteSession(t)
	result, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 16 {
		t.Fatalf("expected existing tools plus delete: %+v", result.Tools)
	}
	found := false
	for _, tool := range result.Tools {
		if tool.Name != "object_delete" {
			continue
		}
		found = true
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint || tool.Annotations.IdempotentHint {
			t.Fatalf("mutation annotations missing: %+v", tool.Annotations)
		}
		for side, value := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
			var expected any
			if err := json.Unmarshal(mustLoadSchema("object_delete."+side+".json"), &expected); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(value, expected) {
				t.Fatalf("published %s schema differs", side)
			}
			resolveToolSchema(t, value)
		}
	}
	if !found {
		t.Fatal("delete tool not registered")
	}
}

func TestObjectDeleteInputSchema(t *testing.T) {
	input := resolveToolSchema(t, mustLoadSchema("object_delete.input.json"))
	for _, area := range []string{"scenarios", "responses"} {
		for _, path := range []string{"file", "группа/файл %2F + & #.json", "group", "parent/ name ", "...", "ab:c", "\u2007", "mappings", "a\u2028b/file"} {
			if err := input.Validate(map[string]any{"area": area, "path": path}); err != nil {
				t.Errorf("valid ObjectPath %q rejected: %v", path, err)
			}
		}
		for _, path := range []string{"", ".", "..", "/file", "file/", "a//file", "./file", "a/./file", "a/../file", " ", "a/ ", "C:file", "a\\file", "a/\u1680", "a/\u2028"} {
			if err := input.Validate(map[string]any{"area": area, "path": path}); err == nil {
				t.Errorf("invalid ObjectPath %q accepted", path)
			}
		}
		for r := rune(0); r <= 0x9f; r++ {
			if r > 0x1f && r < 0x7f {
				continue
			}
			if err := input.Validate(map[string]any{"area": area, "path": "a" + string(r) + "b"}); err == nil {
				t.Errorf("control U+%04X accepted", r)
			}
		}
	}
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"area":"scenarios"}`, `{"path":"file"}`,
		`{"area":"other","path":"file"}`, `{"area":"scenarios","path":null}`, `{"area":"scenarios","path":1}`,
		`{"area":"scenarios","path":"file","recursive":true}`, `{"area":"scenarios","path":"file","force":true}`,
		`{"area":"scenarios","path":"file","confirm":true}`, `{"area":"scenarios","path":"file","newName":"new"}`,
		`{"area":"scenarios","path":"file","host":null}`, `{"area":"scenarios","path":"file","host":""}`,
		`{"area":"scenarios","path":"file","headers":{}}`, `{"area":"scenarios","path":"file","method":"GET"}`,
	} {
		if err := validateSchemaJSON(t, input, raw); err == nil {
			t.Errorf("invalid input accepted: %s", raw)
		}
	}
}

func TestObjectDeleteOutputSchema(t *testing.T) {
	output := resolveToolSchema(t, mustLoadSchema("object_delete.output.json"))
	if err := validateSchemaJSON(t, output, createEnvelopeJSON(204, "success", "null")); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		createEnvelopeJSON(200, "success", "null"), createEnvelopeJSON(201, "success", "null"),
		createEnvelopeJSON(204, "success", `{}`), createEnvelopeJSON(204, "success", `{"deleted":true}`),
		createEnvelopeJSON(204, "success", `{"count":1}`),
	} {
		if err := validateSchemaJSON(t, output, raw); err == nil {
			t.Errorf("invalid 204 success accepted: %s", raw)
		}
	}
	partial := deleteErrorData("MAPPING_DELETE_APPLY_FAILED", new(true), new(true))
	for _, data := range []string{
		strings.Replace(partial, `"deleted":true,`, "", 1),
		strings.Replace(partial, `"deletionStarted":true,`, "", 1),
		strings.Replace(partial, `"deleted":true`, `"deleted":null`, 1),
		strings.Replace(partial, `"deletionStarted":true`, `"deletionStarted":"true"`, 1),
		strings.Replace(partial, `"activeScenario":null,`, "", 1),
		strings.Replace(partial, `"cleanupRequired":true`, `"cleanupRequired":true,"scenarios":[]`, 1),
		deleteErrorData("INTERNAL_ERROR", new(false), new(false)),
		deleteErrorData("SCENARIO_DELETE_STOP_FAILED", nil, nil),
	} {
		if err := validateSchemaJSON(t, output, createEnvelopeJSON(500, "error", data)); err == nil {
			t.Errorf("invalid partial accepted: %s", data)
		}
	}
	for _, raw := range []string{
		`{"host":null,"httpStatus":null,"outcome":"error","data":null,"adapterError":{"code":"INVALID_ARGUMENT","message":"bad"}}`,
		`{"host":"qa","httpStatus":500,"outcome":"unknown","data":null,"adapterError":{"code":"HTTP_TIMEOUT","message":"lost"}}`,
		`{"host":"qa","httpStatus":200,"outcome":"unknown","data":{"future":true},"adapterError":{"code":"UNEXPECTED_HTTP_STATUS","message":"unexpected"}}`,
	} {
		if err := validateSchemaJSON(t, output, raw); err != nil {
			t.Errorf("existing envelope rejected: %v", err)
		}
	}
}

func TestObjectDeleteLocalErrorsBeforeHTTP(t *testing.T) {
	ctx, session, store := objectDeleteSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{}`, `[]`, `null`,
		`{"area":"other","path":"file","host":"missing"}`,
		`{"area":"scenarios","path":"a//file","host":"qa"}`,
		`{"area":"scenarios","path":"..","host":"qa"}`,
		`{"area":"scenarios","path":" ","host":"qa"}`,
		`{"area":"scenarios","path":null,"host":"qa"}`,
		`{"area":"scenarios","path":"file","recursive":true,"host":"qa"}`,
		`{"area":"scenarios","path":"file","url":"http://example.test","host":"qa"}`,
		`{"area":"scenarios","path":"file","host":" "}`,
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "object_delete", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		envelope := scenarioEnvelope(t, result)
		if envelope.Outcome != "error" || envelope.AdapterError == nil || envelope.AdapterError.Code != "INVALID_ARGUMENT" || envelope.Host != nil || envelope.HTTPStatus != nil {
			t.Fatalf("invalid argument reached host/HTTP: %s: %+v", raw, envelope)
		}
	}
	for _, tt := range []struct{ host, code string }{{"", "NO_CURRENT_HOST"}, {"missing", "HOST_NOT_FOUND"}} {
		args := map[string]any{"area": "scenarios", "path": "file"}
		if tt.host != "" {
			args["host"] = tt.host
		}
		e := scenarioEnvelope(t, call(t, ctx, session, "object_delete", args))
		if e.Outcome != "error" || e.AdapterError == nil || e.AdapterError.Code != tt.code {
			t.Fatalf("host failure: %+v", e)
		}
	}
	breakConfig(t)
	e := scenarioEnvelope(t, call(t, ctx, session, "object_delete", map[string]any{"area": "responses", "path": "file", "host": "qa"}))
	if e.AdapterError == nil || e.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 {
		t.Fatalf("local failure dispatched: %+v", e)
	}
}

func TestObjectDeleteBothAreasAndHosts(t *testing.T) {
	ctx, session, store := objectDeleteSession(t)
	var calls atomic.Int64
	var area, prefix, path string
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "DELETE" || r.URL.Path != prefix+"/files/"+area {
			t.Errorf("hidden/wrong operation: %s %s", r.Method, r.URL)
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 1 || len(q["path"]) != 1 || q["path"][0] != path {
			t.Errorf("query changed: %s", r.URL.RawQuery)
		}
		if h := r.Header.Values("X-Zeta-Request"); len(h) != 1 || h[0] != "1" {
			t.Errorf("marker: %v", h)
		}
		if r.Header.Get("Accept") != "application/json" || r.Header.Get("Content-Type") != "" {
			t.Errorf("headers: %v", r.Header)
		}
		for name := range r.Header {
			if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
				t.Errorf("browser header: %s", name)
			}
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 {
			t.Errorf("unexpected DELETE body: %q", body)
		}
		w.WriteHeader(204)
	}))
	defer endpoint.Close()
	for alias, p := range map[string]string{"admin": "/__admin/zeta/api", "plugin": "/__zeta/api"} {
		if _, err := addFixtureHost(ctx, store, alias, endpoint.URL+p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.UpdateSettings(ctx, config.SettingsUpdate{CurrentHostSet: true, CurrentHost: new("admin")}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"scenarios", "responses"} {
		area = a
		for _, host := range []string{"", "plugin"} {
			prefix = "/__admin/zeta/api"
			alias := "admin"
			if host != "" {
				prefix = "/__zeta/api"
				alias = host
			}
			for _, p := range []string{"группа/файл %2F + & #.json", "parent/ name ", "...", "group"} {
				path = p
				args := map[string]any{"area": area, "path": path}
				if host != "" {
					args["host"] = host
				}
				before := calls.Load()
				result := call(t, ctx, session, "object_delete", args)
				e := scenarioEnvelope(t, result)
				if result.IsError || e.Outcome != "success" || e.Host == nil || *e.Host != alias || e.HTTPStatus == nil || *e.HTTPStatus != 204 || string(e.Data) != "null" || e.AdapterError != nil || calls.Load() != before+1 {
					t.Fatalf("204 envelope: %+v", e)
				}
				if err := resolveToolSchema(t, mustLoadSchema("object_delete.output.json")).Validate(result.StructuredContent); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	settings, err := store.GetSettings(ctx)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "admin" {
		t.Fatalf("explicit host changed current: %+v %v", settings, err)
	}
}

func TestObjectDeleteOrdinaryAndPartialErrors(t *testing.T) {
	ctx, session, store := objectDeleteSession(t)
	var status int
	var body string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "DELETE" {
			t.Errorf("hidden operation: %s", r.Method)
		}
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	schema := resolveToolSchema(t, mustLoadSchema("object_delete.output.json"))
	for _, area := range []string{"scenarios", "responses"} {
		cases := []struct {
			status  int
			code    string
			partial bool
		}{
			{400, "INVALID_REQUEST", false},
			{400, "INVALID_PATH", false},
			{400, "NOT_DIRECTORY", false},
			{400, "NOT_FILE", false},
			{403, "REQUEST_ORIGIN_DENIED", false},
			{403, "FORBIDDEN_PATH", false},
			{403, "ACCESS_DENIED", false},
			{404, "NOT_FOUND", false},
			{500, "IO_ERROR", false},
			{500, "INTERNAL_ERROR", false},
		}
		if area == "scenarios" {
			cases = append(cases, []struct {
				status  int
				code    string
				partial bool
			}{
				{400, "INVALID_PATH", true},
				{400, "NOT_DIRECTORY", true},
				{400, "NOT_FILE", true},
				{403, "FORBIDDEN_PATH", true},
				{403, "ACCESS_DENIED", true},
				{404, "NOT_FOUND", true},
				{500, "SCENARIO_DELETE_STOP_FAILED", true},
				{500, "MAPPING_DELETE_APPLY_FAILED", true},
				{500, "IO_ERROR", true},
			}...)
		}
		for _, tt := range cases {
			variants := []*bool{nil}
			if tt.partial {
				variants = []*bool{new(false), new(true)}
			}
			for _, deleted := range variants {
				for _, started := range variants {
					status = tt.status
					body = deleteErrorData(tt.code, deleted, started)
					before := calls.Load()
					result := call(t, ctx, session, "object_delete", map[string]any{"area": area, "path": "group/source.json", "host": "qa"})
					envelope := scenarioEnvelope(t, result)
					if !result.IsError || envelope.Outcome != "error" || envelope.AdapterError != nil || envelope.HTTPStatus == nil || *envelope.HTTPStatus != status ||
						!sameFilesJSON(t, envelope.Data, body) || calls.Load() != before+1 {
						t.Fatalf("error/partial changed: %+v", envelope)
					}
					if err := schema.Validate(result.StructuredContent); err != nil {
						t.Fatalf("documented error rejected: %d %s: %v", status, body, err)
					}
				}
			}
		}
	}
	status = 500
	body = `{"deleted":true,"deletionStarted":true,"path":"group/new.json","error":{"code":"MAPPING_DELETE_APPLY_FAILED","message":"failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true,"future":9007199254740993},"precise":9007199254740993}`
	result := call(t, ctx, session, "object_delete", map[string]any{"area": "scenarios", "path": "group/source.json", "host": "qa"})
	envelope := scenarioEnvelope(t, result)
	if envelope.Outcome != "error" || !sameFilesJSON(t, envelope.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("partial state/numbers changed: %+v", envelope)
	}
	if err := schema.Validate(result.StructuredContent); err == nil {
		t.Fatal("strict error schema accepted future fields")
	}
}

func TestObjectDeleteMCPUncertainResponses(t *testing.T) {
	ctx, session, store := objectDeleteSession(t)
	var responseMu sync.Mutex
	var status int
	var body, action string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responseMu.Lock()
		status, body, action := status, body, action
		responseMu.Unlock()
		calls.Add(1)
		if r.Method != "DELETE" {
			t.Errorf("hidden operation: %s", r.Method)
		}
		if action == "disconnect" {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		if action == "overflow" {
			w.Header().Set("Content-Length", fmt.Sprint(api.MaxBodyBytes+1))
		}
		if status == 307 {
			w.Header().Set("Location", "/not-followed")
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, area := range []string{"scenarios", "responses"} {
		for _, tt := range []struct {
			status             int
			body, action, code string
		}{
			{200, `{"future":9007199254740993}`, "", "UNEXPECTED_HTTP_STATUS"},
			{201, `{"path":"file"}`, "", "UNEXPECTED_HTTP_STATUS"},
			{307, `{"future":null}`, "", "UNEXPECTED_HTTP_STATUS"},
			{409, `{"error":{"code":"ALREADY_EXISTS","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
			{413, `{"error":{"code":"FILE_TOO_LARGE","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
			{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
			{422, `{"error":{"code":"INVALID_MAPPING","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
			{500, "{", "", "INVALID_HTTP_RESPONSE"},
			{500, `{"future":null}`, "", "INVALID_HTTP_RESPONSE"},
			{0, "", "disconnect", "HTTP_TRANSPORT_ERROR"},
			{500, "x", "overflow", "RESPONSE_TOO_LARGE"},
		} {
			responseMu.Lock()
			status, body, action = tt.status, tt.body, tt.action
			responseMu.Unlock()
			before := calls.Load()
			result := call(t, ctx, session, "object_delete", map[string]any{"area": area, "path": "file", "host": "qa"})
			e := scenarioEnvelope(t, result)
			if !result.IsError || e.Outcome != "unknown" || e.AdapterError == nil || e.AdapterError.Code != tt.code || calls.Load() != before+1 {
				t.Fatalf("uncertain DELETE changed/retried: %+v", e)
			}
			if status == 0 && e.HTTPStatus != nil || status != 0 && (e.HTTPStatus == nil || *e.HTTPStatus != status) {
				t.Fatalf("known status lost: %+v", e)
			}
			if strings.HasPrefix(body, "{") && body != "{" && !sameFilesJSON(t, e.Data, body) {
				t.Fatalf("raw body lost: %s", e.Data)
			}
		}
	}
}

func TestResponseDeleteDoesNotRepairMappings(t *testing.T) {
	ctx, session, store := objectDeleteSession(t)
	mapping := `{"response":{"bodyFileName":"responses/source.txt"}}`
	original := mapping
	files := map[string]bool{"responses/source.txt": true, "responses/sub/file.txt": true}
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/scenarios/content") {
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			mapping = body["content"]
			fmt.Fprint(w, `{"saved":true,"mappingUpdated":true}`)
			return
		}
		if r.Method != "DELETE" || r.URL.Path != "/__zeta/api/files/responses" || r.URL.Query().Get("path") != "responses" {
			t.Errorf("unexpected mapping/runtime operation: %s %s", r.Method, r.URL)
			w.WriteHeader(500)
			return
		}
		clear(files)
		w.WriteHeader(204)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	result := call(t, ctx, session, "object_delete", map[string]any{"area": "responses", "path": "responses", "host": "qa"})
	if result.IsError || mapping != original || len(files) != 0 || calls.Load() != 1 {
		t.Fatalf("mapping/reference repaired or hidden call made: %s calls=%d", mapping, calls.Load())
	}
}

func TestObjectDeleteCancellationOutcome(t *testing.T) {
	for _, mode := range []string{"before dispatch", "after dispatch", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int64
			entered := make(chan struct{}, 1)
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				io.Copy(io.Discard, r.Body)
				entered <- struct{}{}
				<-r.Context().Done()
			}))
			defer endpoint.Close()
			client := api.NewClient()
			defer client.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "before dispatch" {
				cancel()
			}
			if mode == "timeout" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
				defer cancel()
			}
			if mode == "after dispatch" {
				go func() {
					select {
					case <-entered:
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			response, adapterError := client.DeleteObject(ctx, endpoint.URL, "scenarios", "file")
			result, err := apiMutationResult("qa", response, adapterError, http.StatusNoContent)
			if err != nil {
				t.Fatal(err)
			}
			envelope := scenarioEnvelope(t, result)
			outcome := "unknown"
			count := int64(1)
			if mode == "before dispatch" {
				outcome = "error"
				count = 0
			}
			code := "HTTP_CANCELED"
			if mode == "timeout" {
				code = "HTTP_TIMEOUT"
			}
			if !result.IsError || envelope.Outcome != outcome || envelope.AdapterError == nil || envelope.AdapterError.Code != code || calls.Load() != count {
				t.Fatalf("cancel outcome: %+v", envelope)
			}
		})
	}
}

func TestObjectDeleteKeepsExistingMCP204Outcomes(t *testing.T) {
	ctx, session, store := objectDeleteSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(204)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		args     map[string]any
		mutation bool
	}{
		{"scenarios_list", map[string]any{}, false},
		{"scenario_files_tree", map[string]any{}, false},
		{"response_files_tree", map[string]any{}, false},
		{"response_file_write", map[string]any{"path": "file", "content": ""}, true},
		{"scenario_file_write", map[string]any{"path": "file", "content": ""}, true},
	}
	for _, area := range []string{"scenarios", "responses"} {
		for _, operation := range []struct {
			name     string
			args     map[string]any
			mutation bool
		}{
			{"file_read", map[string]any{"area": area, "path": "file"}, false},
			{"object_create", map[string]any{"area": area, "path": "file", "type": "file"}, true},
			{"object_rename", map[string]any{"area": area, "path": "file", "newName": "new"}, true},
		} {
			tests = append(tests, operation)
		}
	}
	for _, tt := range tests {
		tt.args["host"] = "qa"
		before := calls.Load()
		result := call(t, ctx, session, tt.name, tt.args)
		e := scenarioEnvelope(t, result)
		outcome := "error"
		if tt.mutation {
			outcome = "unknown"
		}
		if !result.IsError || e.Outcome != outcome || e.HTTPStatus == nil || *e.HTTPStatus != 204 || string(e.Data) != "null" || e.AdapterError == nil || e.AdapterError.Code != "UNEXPECTED_HTTP_STATUS" || calls.Load() != before+1 {
			t.Fatalf("%s changed on 204: %+v", tt.name, e)
		}
	}
}
