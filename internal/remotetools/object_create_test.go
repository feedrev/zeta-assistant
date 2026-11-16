package remotetools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

func objectCreateSession(t *testing.T) (context.Context, *mcp.ClientSession, *config.Store) {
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
	})
}

func createEnvelopeJSON(status int, outcome, data string) string {
	return fmt.Sprintf(`{"host":"qa","httpStatus":%d,"outcome":%q,"data":%s}`, status, outcome, data)
}

func createErrorData(code string, partial bool) string {
	message := "failed"
	if code == "REQUEST_ORIGIN_DENIED" {
		message = "Request origin is not permitted"
	}
	ordinary := fmt.Sprintf(`{"error":{"code":%q,"message":%q}}`, code, message)
	if !partial {
		return ordinary
	}
	return fmt.Sprintf(`{"created":false,"creationStarted":true,"path":"demo","error":{"code":%q,"message":%q},"state":{"activeScenario":null,"installedMappings":[{"id":"11111111-1111-4111-8111-111111111111","sourcePath":"demo/mappings/a.json"}],"cleanupRequired":true}}`, code, message)
}

func TestObjectCreatePublishedSchemas(t *testing.T) {
	ctx, session, _ := objectCreateSession(t)
	result, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 14 {
		t.Fatalf("expected existing tools plus create: %+v", result.Tools)
	}
	found := false
	for _, tool := range result.Tools {
		if tool.Name != "object_create" {
			continue
		}
		found = true
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint || tool.Annotations.IdempotentHint {
			t.Fatalf("mutation annotations missing: %+v", tool.Annotations)
		}
		for side, value := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
			var expected any
			if err := json.Unmarshal(mustLoadSchema("object_create."+side+".json"), &expected); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(value, expected) {
				t.Fatalf("published %s schema differs", side)
			}
			resolveToolSchema(t, value)
		}
	}
	if !found {
		t.Fatal("create tool not registered")
	}
}

func TestObjectCreateInputSchema(t *testing.T) {
	input := resolveToolSchema(t, mustLoadSchema("object_create.input.json"))
	for _, tt := range []struct{ area, kind string }{
		{"scenarios", "file"}, {"scenarios", "directory"}, {"scenarios", "scenario"}, {"responses", "file"}, {"responses", "directory"},
	} {
		for _, path := range []string{"file", "группа/имя %2F + & #.json", "...", "a/.hidden", "a/..x", "a/b c", "a/\u2007"} {
			if err := input.Validate(map[string]any{"area": tt.area, "path": path, "type": tt.kind}); err != nil {
				t.Errorf("valid create rejected: %+v %q: %v", tt, path, err)
			}
		}
	}
	for _, path := range []string{"", ".", "..", "/file", "file/", "a//file", "./file", "a/./file", "a/../file", " ", "a/ ", "a/\u1680", "a/\u2000", "a/\u2028", "C:file", "a\\file", "a\x00b"} {
		if err := input.Validate(map[string]any{"area": "scenarios", "path": path, "type": "file"}); err == nil {
			t.Errorf("invalid ObjectPath accepted: %q", path)
		}
	}
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"area":"scenarios","path":"file"}`,
		`{"area":"scenarios","type":"file"}`, `{"path":"file","type":"file"}`,
		`{"area":"responses","path":"file","type":"scenario"}`,
		`{"area":"other","path":"file","type":"file"}`,
		`{"area":"scenarios","path":"file","type":null}`,
		`{"area":"scenarios","path":"file","type":"file","content":""}`,
		`{"area":"scenarios","path":"file","type":"file","host":null}`,
		`{"area":"scenarios","path":"file","type":"file","url":"http://example.test"}`,
	} {
		if err := validateSchemaJSON(t, input, raw); err == nil {
			t.Errorf("invalid input accepted: %s", raw)
		}
	}
}

func TestObjectCreateOutputSchema(t *testing.T) {
	output := resolveToolSchema(t, mustLoadSchema("object_create.output.json"))
	for _, kind := range []string{"file", "directory", "scenario"} {
		raw := fmt.Sprintf(`{"path":"demo","type":%q}`, kind)
		if err := validateSchemaJSON(t, output, createEnvelopeJSON(201, "success", raw)); err != nil {
			t.Errorf("overlapping success union rejected: %v", err)
		}
	}
	for _, data := range []string{
		`{}`, `null`, `{"path":"file"}`, `{"type":"file"}`,
		`{"path":null,"type":"file"}`, `{"path":"file","type":"other"}`,
		`{"path":"file","type":"file","created":true}`,
	} {
		if err := validateSchemaJSON(t, output, createEnvelopeJSON(201, "success", data)); err == nil {
			t.Errorf("invalid success accepted: %s", data)
		}
	}
	if err := validateSchemaJSON(t, output, createEnvelopeJSON(200, "success", `{"path":"file","type":"file"}`)); err == nil {
		t.Fatal("success with status 200 accepted")
	}
	partial := createErrorData("SCENARIO_CREATE_FAILED", true)
	for _, data := range []string{
		strings.Replace(partial, `"created":false`, `"created":true`, 1),
		strings.Replace(partial, `"creationStarted":true`, `"creationStarted":false`, 1),
		strings.Replace(partial, `"creationStarted":true,`, "", 1),
		strings.Replace(partial, `"activeScenario":null,`, "", 1),
		strings.Replace(partial, `"cleanupRequired":true`, `"cleanupRequired":true,"scenarios":[]`, 1),
		createErrorData("SCENARIO_CREATE_FAILED", false),
	} {
		if err := validateSchemaJSON(t, output, createEnvelopeJSON(500, "error", data)); err == nil {
			t.Errorf("invalid partial accepted: %s", data)
		}
	}
	for _, raw := range []string{
		`{"host":null,"httpStatus":null,"outcome":"error","data":null,"adapterError":{"code":"INVALID_ARGUMENT","message":"bad"}}`,
		`{"host":"qa","httpStatus":201,"outcome":"unknown","data":null,"adapterError":{"code":"HTTP_TIMEOUT","message":"lost"}}`,
	} {
		if err := validateSchemaJSON(t, output, raw); err != nil {
			t.Errorf("existing envelope rejected: %v", err)
		}
	}
}

func TestObjectCreateLocalErrorsBeforeHTTP(t *testing.T) {
	ctx, session, store := objectCreateSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{}`, `[]`, `null`,
		`{"area":"responses","path":"file","type":"scenario","host":"missing"}`,
		`{"area":"scenarios","path":"a//file","type":"file","host":"qa"}`,
		`{"area":"scenarios","path":".","type":"file","host":"qa"}`,
		`{"area":"scenarios","path":"file","type":"file","content":"","host":"qa"}`,
		`{"area":"scenarios","path":"file","type":"file","headers":{},"host":"qa"}`,
		`{"area":"scenarios","path":"file","type":"file","host":" "}`,
		`{"area":"scenarios","path":"file","type":null,"host":"qa"}`,
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "object_create", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		envelope := scenarioEnvelope(t, result)
		if envelope.Outcome != "error" || envelope.AdapterError == nil || envelope.AdapterError.Code != "INVALID_ARGUMENT" || envelope.Host != nil || envelope.HTTPStatus != nil {
			t.Fatalf("invalid argument reached host/HTTP: %s / %+v", raw, envelope)
		}
	}
	for _, tt := range []struct{ host, code string }{{"", "NO_CURRENT_HOST"}, {"missing", "HOST_NOT_FOUND"}} {
		args := map[string]any{"area": "scenarios", "path": "file", "type": "file"}
		if tt.host != "" {
			args["host"] = tt.host
		}
		envelope := scenarioEnvelope(t, call(t, ctx, session, "object_create", args))
		if envelope.Outcome != "error" || envelope.AdapterError == nil || envelope.AdapterError.Code != tt.code {
			t.Fatalf("host failure lost: %+v", envelope)
		}
	}
	breakConfig(t)
	envelope := scenarioEnvelope(t, call(t, ctx, session, "object_create", map[string]any{"area": "responses", "path": "file", "type": "file", "host": "qa"}))
	if envelope.AdapterError == nil || envelope.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 {
		t.Fatalf("local failures dispatched HTTP: %+v, calls=%d", envelope, calls.Load())
	}
}

func TestObjectCreateAllCombinationsAndHosts(t *testing.T) {
	ctx, session, store := objectCreateSession(t)
	var calls atomic.Int64
	path := "группа/имя %2F + & #.json"
	var area, kind, prefix string
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != prefix+"/files/"+area || r.URL.RawQuery != "" {
			t.Errorf("hidden/wrong operation: %s %s", r.Method, r.URL)
		}
		if h := r.Header.Values("X-Zeta-Request"); len(h) != 1 || h[0] != "1" {
			t.Errorf("marker: %v", h)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || body["path"] != path || body["type"] != kind {
			t.Errorf("body changed: %+v, %v", body, err)
		}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(body)
	}))
	defer endpoint.Close()
	for alias, p := range map[string]string{"admin": "/__admin/zeta/api", "public": "/__zeta/api/"} {
		if _, err := addFixtureHost(ctx, store, alias, endpoint.URL+p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.UpdateSettings(ctx, config.SettingsUpdate{CurrentHostSet: true, CurrentHost: new("admin")}); err != nil {
		t.Fatal(err)
	}
	schema := resolveToolSchema(t, mustLoadSchema("object_create.output.json"))
	for _, tt := range []struct{ area, kind string }{
		{"scenarios", "file"}, {"scenarios", "directory"}, {"scenarios", "scenario"}, {"responses", "file"}, {"responses", "directory"},
	} {
		area, kind = tt.area, tt.kind
		for _, alias := range []string{"admin", "public"} {
			prefix = "/__admin/zeta/api"
			args := map[string]any{"area": area, "path": path, "type": kind}
			if alias == "public" {
				prefix = "/__zeta/api"
				args["host"] = alias
			}
			before := calls.Load()
			result := call(t, ctx, session, "object_create", args)
			envelope := scenarioEnvelope(t, result)
			want := fmt.Sprintf(`{"path":%q,"type":%q}`, path, kind)
			if result.IsError || envelope.Outcome != "success" || envelope.Host == nil || *envelope.Host != alias || envelope.HTTPStatus == nil || *envelope.HTTPStatus != 201 ||
				!sameFilesJSON(t, envelope.Data, want) || calls.Load() != before+1 {
				t.Fatalf("create result changed/retried: %+v", envelope)
			}
			if err := schema.Validate(result.StructuredContent); err != nil {
				t.Fatal(err)
			}
		}
	}
	settings, err := store.GetSettings(ctx)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "admin" {
		t.Fatalf("explicit host changed current: %+v, %v", settings, err)
	}
}

func TestObjectCreateOrdinaryAndPartialErrors(t *testing.T) {
	ctx, session, store := objectCreateSession(t)
	var status int
	var body string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" {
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
	schema := resolveToolSchema(t, mustLoadSchema("object_create.output.json"))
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
			{409, "ALREADY_EXISTS", false},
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
				{409, "ALREADY_EXISTS", true},
				{500, "SCENARIO_CREATE_FAILED", true},
				{500, "IO_ERROR", true},
			}...)
		}
		for _, tt := range cases {
			status = tt.status
			body = createErrorData(tt.code, tt.partial)
			before := calls.Load()
			result := call(t, ctx, session, "object_create", map[string]any{"area": area, "path": "file", "type": "file", "host": "qa"})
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
	status = 500
	body = `{"created":false,"creationStarted":true,"path":"file","error":{"code":"SCENARIO_CREATE_FAILED","message":"failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true,"future":9007199254740993},"precise":9007199254740993}`
	result := call(t, ctx, session, "object_create", map[string]any{"area": "scenarios", "path": "file", "type": "file", "host": "qa"})
	envelope := scenarioEnvelope(t, result)
	if envelope.Outcome != "error" || !sameFilesJSON(t, envelope.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("partial raw fields/numbers changed: %+v", envelope)
	}
	if err := schema.Validate(result.StructuredContent); err == nil {
		t.Fatal("strict error schema accepted future fields")
	}
}

func TestObjectCreateMCPUncertainResponses(t *testing.T) {
	ctx, session, store := objectCreateSession(t)
	var responseMu sync.Mutex
	var status int
	var body, action string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responseMu.Lock()
		status, body, action := status, body, action
		responseMu.Unlock()
		calls.Add(1)
		if r.Method != "POST" {
			t.Errorf("hidden operation: %s", r.Method)
		}
		io.Copy(io.Discard, r.Body)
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
			{200, `{"path":"file","type":"file"}`, "", "UNEXPECTED_HTTP_STATUS"},
			{413, `{"error":{"code":"FILE_TOO_LARGE","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
			{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
			{422, `{"error":{"code":"INVALID_MAPPING","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
			{307, `{"future":null}`, "", "UNEXPECTED_HTTP_STATUS"},
			{201, "{", "", "INVALID_HTTP_RESPONSE"},
			{500, `{"future":null}`, "", "INVALID_HTTP_RESPONSE"},
			{0, "", "disconnect", "HTTP_TRANSPORT_ERROR"},
			{201, "x", "overflow", "RESPONSE_TOO_LARGE"},
		} {
			responseMu.Lock()
			status, body, action = tt.status, tt.body, tt.action
			responseMu.Unlock()
			before := calls.Load()
			result := call(t, ctx, session, "object_create", map[string]any{"area": area, "path": "file", "type": "file", "host": "qa"})
			envelope := scenarioEnvelope(t, result)
			if !result.IsError || envelope.Outcome != "unknown" || envelope.AdapterError == nil || envelope.AdapterError.Code != tt.code || calls.Load() != before+1 {
				t.Fatalf("uncertain POST changed/retried: %+v", envelope)
			}
			if tt.status == 0 && envelope.HTTPStatus != nil || tt.status != 0 && (envelope.HTTPStatus == nil || *envelope.HTTPStatus != tt.status) {
				t.Fatalf("known status lost: %+v", envelope)
			}
			if strings.HasPrefix(body, "{") && body != "{" && !sameFilesJSON(t, envelope.Data, body) {
				t.Fatalf("parseable body lost: %s", envelope.Data)
			}
		}
	}
}

func TestObjectCreateCancellationOutcome(t *testing.T) {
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
			response, adapterError := client.CreateObject(ctx, endpoint.URL, "scenarios", "file", "file")
			result, err := apiMutationResult("qa", response, adapterError, http.StatusCreated)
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
