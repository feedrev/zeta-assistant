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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const activatedState = `{"activeScenario":"server/сценарий","installedMappings":[{"id":"11111111-1111-4111-8111-111111111111","sourcePath":"server/mappings/файл.json"}],"cleanupRequired":false}`

func scenarioActivateSession(t *testing.T) (context.Context, *mcp.ClientSession, *config.Store) {
	t.Helper()
	client := api.NewClient()
	t.Cleanup(client.Close)
	return toolSession(t, func(server *mcp.Server, store *config.Store) { RegisterScenarioActivate(server, store, client) })
}

func TestScenarioActivatePublishedSchemas(t *testing.T) {
	ctx, session, _ := scenarioActivateSession(t)
	result, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 1 || result.Tools[0].Name != "scenario_activate" {
		t.Fatalf("activation missing: %+v", result)
	}
	tool := result.Tools[0]
	if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint || tool.Annotations.IdempotentHint || tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint {
		t.Fatalf("annotations: %+v", tool.Annotations)
	}
	for side, value := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
		var expected any
		if err := json.Unmarshal(mustLoadSchema("scenario_activate."+side+".json"), &expected); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(value, expected) {
			t.Fatalf("published %s schema differs", side)
		}
		resolveToolSchema(t, value)
	}
}

func TestScenarioActivateInputSchema(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("scenario_activate.input.json"))
	for _, path := range []string{"demo", "группа/сценарий %2F + & #", "group//./demo", ".", "parent/", " parent/name ", "...", " ", "a\u2028b/demo"} {
		if err := schema.Validate(map[string]any{"path": path}); err != nil {
			t.Errorf("OpenAPI WorkspacePath rejected: %q %v", path, err)
		}
	}
	for _, path := range []string{"", "/demo", "C:demo", "a\\b", "..", "../demo", "a/../demo"} {
		if err := schema.Validate(map[string]any{"path": path}); err == nil {
			t.Errorf("invalid WorkspacePath accepted: %q", path)
		}
	}
	for r := rune(0); r <= 0x9f; r++ {
		if r > 0x1f && r < 0x7f {
			continue
		}
		if err := schema.Validate(map[string]any{"path": "a" + string(r) + "b"}); err == nil {
			t.Errorf("control U+%04X accepted", r)
		}
	}
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"path":null}`, `{"path":1}`, `{"path":"demo","host":null}`, `{"path":"demo","host":""}`,
		`{"path":"demo","force":true}`, `{"path":"demo","reset":true}`, `{"path":"demo","cleanup":true}`, `{"path":"demo","area":"scenarios"}`, `{"path":"demo","url":"http://example.test"}`,
	} {
		if err := validateSchemaJSON(t, schema, raw); err == nil {
			t.Errorf("invalid input accepted: %s", raw)
		}
	}
}

func TestScenarioActivateOutputSchema(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("scenario_activate.output.json"))
	for _, data := range []string{activatedState, `{"activeScenario":null,"installedMappings":[],"cleanupRequired":true}`} {
		if err := validateSchemaJSON(t, schema, schemaSuccess(data)); err != nil {
			t.Fatal(err)
		}
	}
	for _, data := range []string{
		"null", `{}`,
		`{"activeScenario":null,"installedMappings":[],"cleanupRequired":false,"scenarios":[]}`,
		`{"installedMappings":[],"cleanupRequired":false}`,
		`{"activeScenario":null,"installedMappings":[{"id":"short","sourcePath":"file"}],"cleanupRequired":false}`,
	} {
		if err := validateSchemaJSON(t, schema, schemaSuccess(data)); err == nil {
			t.Errorf("invalid success accepted: %s", data)
		}
	}
	if err := validateSchemaJSON(t, schema, createEnvelopeJSON(201, "success", activatedState)); err == nil {
		t.Fatal("activation accepted 201")
	}
	for _, data := range []string{
		`{"error":{"code":"ACTIVATION_FAILED","message":"failed"}}`,
		`{"error":{"code":"IO_ERROR","message":"failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true}}`,
		`{"error":{"code":"CLEANUP_FAILED","message":"failed"},"state":{"installedMappings":[],"cleanupRequired":true}}`,
		`{"error":{"code":"CLEANUP_FAILED","message":"failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true},"activated":false}`,
	} {
		if err := validateSchemaJSON(t, schema, createEnvelopeJSON(500, "error", data)); err == nil {
			t.Errorf("invalid runtime error accepted: %s", data)
		}
	}
	for _, raw := range []string{
		`{"host":null,"httpStatus":null,"outcome":"error","data":null,"adapterError":{"code":"INVALID_ARGUMENT","message":"bad"}}`,
		`{"host":"qa","httpStatus":200,"outcome":"unknown","data":null,"adapterError":{"code":"HTTP_TIMEOUT","message":"lost"}}`,
	} {
		if err := validateSchemaJSON(t, schema, raw); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScenarioActivateLocalErrorsBeforeHTTP(t *testing.T) {
	ctx, session, store := scenarioActivateSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"path":null}`,
		`{"path":"../demo","host":"missing"}`,
		`{"path":"demo","force":true,"host":"missing"}`,
		`{"path":"demo","reset":true,"host":"qa"}`,
		`{"path":"demo","cleanup":true,"host":"qa"}`,
		`{"path":"demo","host":null}`,
		`{"path":"demo","host":" "}`,
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "scenario_activate", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		e := scenarioEnvelope(t, result)
		if e.Outcome != "error" || e.AdapterError == nil || e.AdapterError.Code != "INVALID_ARGUMENT" || e.Host != nil || e.HTTPStatus != nil {
			t.Fatalf("argument reached host/HTTP: %s %+v", raw, e)
		}
	}
	for _, tt := range []struct{ host, code string }{{"", "NO_CURRENT_HOST"}, {"missing", "HOST_NOT_FOUND"}} {
		args := map[string]any{"path": "demo"}
		if tt.host != "" {
			args["host"] = tt.host
		}
		e := scenarioEnvelope(t, call(t, ctx, session, "scenario_activate", args))
		if e.Outcome != "error" || e.AdapterError == nil || e.AdapterError.Code != tt.code || e.Host != nil || e.HTTPStatus != nil {
			t.Fatalf("host failure changed: %+v", e)
		}
	}
	breakConfig(t)
	e := scenarioEnvelope(t, call(t, ctx, session, "scenario_activate", map[string]any{"path": "demo", "host": "qa"}))
	if e.AdapterError == nil || e.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 || e.Host != nil || e.HTTPStatus != nil {
		t.Fatalf("local storage failure dispatched: %+v", e)
	}
}

func TestScenarioActivateBothHostsAndPrefixes(t *testing.T) {
	ctx, session, store := scenarioActivateSession(t)
	var prefix, path string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != prefix+"/scenarios/activate" || r.URL.RawQuery != "" {
			t.Errorf("hidden stop/GET/cleanup: %s %s", r.Method, r.URL)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["path"] != path {
			t.Errorf("activation body changed: %v %v", body, err)
		}
		if h := r.Header.Values("X-Zeta-Request"); len(h) != 1 || h[0] != "1" {
			t.Errorf("marker: %v", h)
		}
		if r.Header.Get("Accept") != "application/json" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("headers: %v", r.Header)
		}
		for name := range r.Header {
			if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
				t.Errorf("browser header: %s", name)
			}
		}
		fmt.Fprint(w, activatedState)
	}))
	defer endpoint.Close()
	for alias, p := range map[string]string{"admin": "/__admin/zeta/api", "public": "/__zeta/api"} {
		if _, err := addFixtureHost(ctx, store, alias, endpoint.URL+p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.UpdateSettings(ctx, config.SettingsUpdate{CurrentHostSet: true, CurrentHost: new("admin")}); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"", "public"} {
		prefix = "/__admin/zeta/api"
		alias := "admin"
		if host != "" {
			prefix = "/__zeta/api"
			alias = host
		}
		for _, p := range []string{"группа/сценарий %2F + & #", "group//./demo", "demo", "demo"} {
			path = p
			args := map[string]any{"path": path}
			if host != "" {
				args["host"] = host
			}
			before := calls.Load()
			result := call(t, ctx, session, "scenario_activate", args)
			e := scenarioEnvelope(t, result)
			if e.Outcome != "success" || e.Host == nil || *e.Host != alias || e.HTTPStatus == nil || *e.HTTPStatus != 200 || e.AdapterError != nil || !sameFilesJSON(t, e.Data, activatedState) || calls.Load() != before+1 {
				t.Fatalf("activation result: %+v", e)
			}
		}
	}
	settings, err := store.GetSettings(ctx)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "admin" {
		t.Fatalf("explicit host changed current: %+v %v", settings, err)
	}
}

func TestScenarioActivateDocumentedErrorsAndState(t *testing.T) {
	ctx, session, store := scenarioActivateSession(t)
	var status int
	var body string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/__zeta/api/scenarios/activate" {
			t.Errorf("hidden stop/GET: %s %s", r.Method, r.URL)
		}
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	schema := resolveToolSchema(t, mustLoadSchema("scenario_activate.output.json"))
	for _, tt := range []struct {
		status int
		code   string
	}{
		{400, "INVALID_REQUEST"},
		{400, "INVALID_PATH"},
		{400, "NOT_DIRECTORY"},
		{400, "NOT_FILE"},
		{403, "REQUEST_ORIGIN_DENIED"},
		{403, "FORBIDDEN_PATH"},
		{403, "ACCESS_DENIED"},
		{404, "NOT_FOUND"},
		{413, "FILE_TOO_LARGE"},
		{415, "UNSUPPORTED_TEXT"},
		{422, "INVALID_MAPPING"},
		{422, "SCENARIO_LIMIT_EXCEEDED"},
		{500, "IO_ERROR"},
		{500, "INTERNAL_ERROR"},
		{500, "ACTIVATION_FAILED"},
		{500, "CLEANUP_FAILED"},
	} {
		cleanupVariants := []bool{false}
		if tt.code == "ACTIVATION_FAILED" || tt.code == "CLEANUP_FAILED" {
			cleanupVariants = append(cleanupVariants, true)
		}
		for _, cleanup := range cleanupVariants {
			status = tt.status
			message := "ошибка"
			if tt.code == "REQUEST_ORIGIN_DENIED" {
				message = "Request origin is not permitted"
			}
			body = fmt.Sprintf(`{"error":{"code":%q,"message":%q}}`, tt.code, message)
			if tt.code == "ACTIVATION_FAILED" || tt.code == "CLEANUP_FAILED" {
				state := strings.Replace(activatedState, `"activeScenario":"server/сценарий"`, `"activeScenario":null`, 1)
				if cleanup {
					state = strings.Replace(state, `"cleanupRequired":false`, `"cleanupRequired":true`, 1)
				}
				body = strings.TrimSuffix(body, "}") + `,"state":` + state + "}"
			}
			before := calls.Load()
			result := call(t, ctx, session, "scenario_activate", map[string]any{"path": "demo", "host": "qa"})
			e := scenarioEnvelope(t, result)
			if e.Outcome != "error" || e.HTTPStatus == nil || *e.HTTPStatus != status || e.AdapterError != nil || !sameFilesJSON(t, e.Data, body) || calls.Load() != before+1 {
				t.Fatalf("documented error changed/compensated: %+v", e)
			}
			if err := schema.Validate(result.StructuredContent); err != nil {
				t.Fatalf("documented error rejected: %s %v", body, err)
			}
		}
	}
	status = 500
	body = `{"error":{"code":"CLEANUP_FAILED","message":"ошибка"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true,"future":9007199254740993},"precise":9007199254740993}`
	result := call(t, ctx, session, "scenario_activate", map[string]any{"path": "demo", "host": "qa"})
	e := scenarioEnvelope(t, result)
	if e.Outcome != "error" || !sameFilesJSON(t, e.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("raw state/numbers changed: %+v", e)
	}
	if err := schema.Validate(result.StructuredContent); err == nil {
		t.Fatal("strict schema relaxed for future fields")
	}
	status = 200
	body = `{"activeScenario":null,"installedMappings":[],"cleanupRequired":true}`
	e = scenarioEnvelope(t, call(t, ctx, session, "scenario_activate", map[string]any{"path": "demo", "host": "qa"}))
	if e.Outcome != "success" {
		t.Fatalf("outcome inferred from runtime fields: %+v", e)
	}
	body = `{"future":9007199254740993}`
	result = call(t, ctx, session, "scenario_activate", map[string]any{"path": "demo", "host": "qa"})
	e = scenarioEnvelope(t, result)
	if e.Outcome != "success" || !sameFilesJSON(t, e.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("Go subject validation added: %+v", e)
	}
	if err := schema.Validate(result.StructuredContent); err == nil {
		t.Fatal("strict RuntimeState schema relaxed")
	}
}

func TestScenarioActivateMCPUnknownResponses(t *testing.T) {
	ctx, session, store := scenarioActivateSession(t)
	var responseMu sync.Mutex
	var status int
	var body, action string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responseMu.Lock()
		status, body, action := status, body, action
		responseMu.Unlock()
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/__zeta/api/scenarios/activate" {
			t.Errorf("hidden operation: %s %s", r.Method, r.URL)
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
			w.Header().Set("Location", "/must-not-follow")
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		status             int
		body, action, code string
	}{
		{201, activatedState, "", "UNEXPECTED_HTTP_STATUS"},
		{204, "", "", "UNEXPECTED_HTTP_STATUS"},
		{307, `{"future":null}`, "", "UNEXPECTED_HTTP_STATUS"},
		{409, `{"error":{"code":"MAPPING_ID_CONFLICT","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
		{200, "{", "", "INVALID_HTTP_RESPONSE"},
		{500, `{"future":null}`, "", "INVALID_HTTP_RESPONSE"},
		{0, "", "disconnect", "HTTP_TRANSPORT_ERROR"},
		{200, "x", "overflow", "RESPONSE_TOO_LARGE"},
	} {
		responseMu.Lock()
		status, body, action = tt.status, tt.body, tt.action
		responseMu.Unlock()
		before := calls.Load()
		result := call(t, ctx, session, "scenario_activate", map[string]any{"path": "demo", "host": "qa"})
		e := scenarioEnvelope(t, result)
		if e.Outcome != "unknown" || e.AdapterError == nil || e.AdapterError.Code != tt.code || calls.Load() != before+1 {
			t.Fatalf("ambiguous activation changed/retried: %+v", e)
		}
		if status == 0 && e.HTTPStatus != nil || status != 0 && (e.HTTPStatus == nil || *e.HTTPStatus != status) {
			t.Fatalf("known status lost: %+v", e)
		}
	}
}

func TestScenarioActivateCancellationOutcome(t *testing.T) {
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
			response, adapterError := client.ActivateScenario(ctx, endpoint.URL, "demo")
			result, err := apiMutationResult("qa", response, adapterError, http.StatusOK)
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
