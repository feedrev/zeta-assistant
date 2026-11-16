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

const (
	stoppedState       = `{"activeScenario":null,"installedMappings":[],"cleanupRequired":false}`
	stopCleanupFailure = `{"error":{"code":"CLEANUP_FAILED","message":"Runtime cleanup failed; retry stop. native reset failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true}}`
)

func scenarioStopSession(t *testing.T) (context.Context, *mcp.ClientSession, *config.Store) {
	t.Helper()
	client := api.NewClient()
	t.Cleanup(client.Close)
	return toolSession(t, func(server *mcp.Server, store *config.Store) { RegisterScenarioStop(server, store, client) })
}

func TestScenarioStopPublishedSchemas(t *testing.T) {
	ctx, session, _ := scenarioStopSession(t)
	result, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 1 || result.Tools[0].Name != "scenario_stop" {
		t.Fatalf("stop missing: %+v", result)
	}
	tool := result.Tools[0]
	if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint || tool.Annotations.IdempotentHint || tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint {
		t.Fatalf("annotations: %+v", tool.Annotations)
	}
	for name, value := range map[string]any{"scenarios_list.input.json": tool.InputSchema, "scenario_stop.output.json": tool.OutputSchema} {
		var expected any
		if err := json.Unmarshal(mustLoadSchema(name), &expected); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(value, expected) {
			t.Fatalf("published %s schema differs", name)
		}
		resolveToolSchema(t, value)
	}
}

func TestScenarioStopOutputSchema(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("scenario_stop.output.json"))
	if err := validateSchemaJSON(t, schema, schemaSuccess(stoppedState)); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{
		"null", `{}`,
		`{"activeScenario":null,"installedMappings":[],"cleanupRequired":false,"scenarios":[]}`,
		`{"installedMappings":[],"cleanupRequired":false}`,
		`{"activeScenario":null,"installedMappings":[],"cleanupRequired":null}`,
		`{"activeScenario":null,"installedMappings":[{"id":"short","sourcePath":"file"}],"cleanupRequired":false}`,
	} {
		if err := validateSchemaJSON(t, schema, schemaSuccess(data)); err == nil {
			t.Errorf("invalid success accepted: %s", data)
		}
	}
	for _, status := range []int{201, 204} {
		if err := validateSchemaJSON(t, schema, createEnvelopeJSON(status, "success", stoppedState)); err == nil {
			t.Errorf("stop accepted success status %d", status)
		}
	}
	if err := validateSchemaJSON(t, schema, createEnvelopeJSON(500, "error", stopCleanupFailure)); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{
		`{"error":{"code":"CLEANUP_FAILED","message":"failed"}}`,
		`{"error":{"code":"IO_ERROR","message":"failed"}}`,
		strings.Replace(stopCleanupFailure, `"CLEANUP_FAILED"`, `"INTERNAL_ERROR"`, 1),
		strings.Replace(stopCleanupFailure, `"activeScenario":null,`, "", 1),
		strings.Replace(stopCleanupFailure, `"cleanupRequired":true`, `"cleanupRequired":true,"scenarios":[]`, 1),
		strings.TrimSuffix(stopCleanupFailure, "}") + `,"stopped":false}`,
	} {
		if err := validateSchemaJSON(t, schema, createEnvelopeJSON(500, "error", data)); err == nil {
			t.Errorf("invalid runtime error accepted: %s", data)
		}
	}
	for _, raw := range []string{
		`{"host":null,"httpStatus":null,"outcome":"error","data":null,"adapterError":{"code":"NO_CURRENT_HOST","message":"missing"}}`,
		`{"host":"qa","httpStatus":200,"outcome":"unknown","data":null,"adapterError":{"code":"HTTP_TIMEOUT","message":"lost"}}`,
		`{"host":"qa","httpStatus":404,"outcome":"unknown","data":{"error":{"code":"NOT_FOUND","message":"unexpected"}},"adapterError":{"code":"UNEXPECTED_HTTP_STATUS","message":"unexpected"}}`,
	} {
		if err := validateSchemaJSON(t, schema, raw); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScenarioStopLocalErrorsBeforeHTTP(t *testing.T) {
	ctx, session, store := scenarioStopSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`null`, `[]`, `"qa"`,
		`{"path":"demo","host":"missing"}`, `{"force":true,"host":"missing"}`,
		`{"cleanup":true,"host":"qa"}`, `{"reset":true,"host":"qa"}`,
		`{"host":null}`, `{"host":1}`, `{"host":""}`, `{"host":" "}`, `{"url":"http://example.test","host":"qa"}`,
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "scenario_stop", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		e := scenarioEnvelope(t, result)
		if e.Outcome != "error" || e.AdapterError == nil || e.AdapterError.Code != "INVALID_ARGUMENT" || e.Host != nil || e.HTTPStatus != nil || string(e.Data) != "null" {
			t.Fatalf("argument reached host/HTTP: %s %+v", raw, e)
		}
	}
	omitted, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "scenario_stop"})
	if err != nil {
		t.Fatal(err)
	}
	e := scenarioEnvelope(t, omitted)
	if e.Outcome != "error" || e.AdapterError == nil || e.AdapterError.Code != "NO_CURRENT_HOST" || e.Host != nil || e.HTTPStatus != nil {
		t.Fatalf("omitted host changed: %+v", e)
	}
	e = scenarioEnvelope(t, call(t, ctx, session, "scenario_stop", map[string]any{"host": "missing"}))
	if e.Outcome != "error" || e.AdapterError == nil || e.AdapterError.Code != "HOST_NOT_FOUND" || e.Host != nil || e.HTTPStatus != nil {
		t.Fatalf("unknown host changed: %+v", e)
	}
	breakConfig(t)
	e = scenarioEnvelope(t, call(t, ctx, session, "scenario_stop", map[string]any{"host": "qa"}))
	if e.AdapterError == nil || e.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 || e.Host != nil || e.HTTPStatus != nil {
		t.Fatalf("local storage failure dispatched: %+v", e)
	}
}

func TestScenarioStopBothHostsAndPrefixes(t *testing.T) {
	ctx, session, store := scenarioStopSession(t)
	var prefix string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != prefix+"/scenarios/stop" || r.URL.RawQuery != "" {
			t.Errorf("hidden GET/activate/journal operation: %s %s", r.Method, r.URL)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 || r.ContentLength != 0 {
			t.Errorf("stop body: %q %v", body, err)
		}
		if h := r.Header.Values("X-Zeta-Request"); len(h) != 1 || h[0] != "1" {
			t.Errorf("marker: %v", h)
		}
		if r.Header.Get("Accept") != "application/json" || len(r.Header.Values("Content-Type")) != 0 {
			t.Errorf("headers: %v", r.Header)
		}
		for name := range r.Header {
			if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
				t.Errorf("browser header: %s", name)
			}
		}
		fmt.Fprint(w, stoppedState)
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
		for range 2 {
			before := calls.Load()
			params := &mcp.CallToolParams{Name: "scenario_stop"}
			if host != "" {
				params.Arguments = map[string]any{"host": host}
			}
			result, err := session.CallTool(ctx, params)
			if err != nil {
				t.Fatal(err)
			}
			e := scenarioEnvelope(t, result)
			if e.Outcome != "success" || e.Host == nil || *e.Host != alias || e.HTTPStatus == nil || *e.HTTPStatus != 200 || e.AdapterError != nil || !sameFilesJSON(t, e.Data, stoppedState) || calls.Load() != before+1 {
				t.Fatalf("stop result: %+v", e)
			}
		}
	}
	settings, err := store.GetSettings(ctx)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "admin" {
		t.Fatalf("explicit host changed current: %+v %v", settings, err)
	}
}

func TestScenarioStopDocumentedErrorsAndRawState(t *testing.T) {
	ctx, session, store := scenarioStopSession(t)
	var status int
	var body string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/__zeta/api/scenarios/stop" {
			t.Errorf("hidden GET/retry/activate: %s %s", r.Method, r.URL)
		}
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	schema := resolveToolSchema(t, mustLoadSchema("scenario_stop.output.json"))
	for _, tt := range []struct {
		status int
		body   string
	}{
		{200, stoppedState},
		{400, `{"error":{"code":"INVALID_REQUEST","message":"bad"}}`},
		{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`},
		{500, `{"error":{"code":"INTERNAL_ERROR","message":"failed"}}`},
		{500, stopCleanupFailure},
	} {
		status, body = tt.status, tt.body
		before := calls.Load()
		result := call(t, ctx, session, "scenario_stop", map[string]any{"host": "qa"})
		e := scenarioEnvelope(t, result)
		outcome := "error"
		if status == 200 {
			outcome = "success"
		}
		if e.Outcome != outcome || e.HTTPStatus == nil || *e.HTTPStatus != status || e.AdapterError != nil || !sameFilesJSON(t, e.Data, body) || calls.Load() != before+1 {
			t.Fatalf("documented result changed/retried: %+v", e)
		}
		if err := schema.Validate(result.StructuredContent); err != nil {
			t.Fatalf("documented response rejected: %s %v", body, err)
		}
	}
	status = 500
	body = `{"error":{"code":"CLEANUP_FAILED","message":"Runtime cleanup failed; retry stop. ошибка"},"state":{"activeScenario":null,"installedMappings":[{"id":"11111111-1111-4111-8111-111111111111","sourcePath":"группа/mappings/файл.json"}],"cleanupRequired":true,"future":9007199254740993},"precise":9007199254740993}`
	result := call(t, ctx, session, "scenario_stop", map[string]any{"host": "qa"})
	e := scenarioEnvelope(t, result)
	if e.Outcome != "error" || !sameFilesJSON(t, e.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("raw state/numbers changed: %+v", e)
	}
	if err := schema.Validate(result.StructuredContent); err == nil {
		t.Fatal("strict schema relaxed for future fields")
	}
	status = 200
	body = `{"future":9007199254740993}`
	result = call(t, ctx, session, "scenario_stop", map[string]any{"host": "qa"})
	e = scenarioEnvelope(t, result)
	if e.Outcome != "success" || !sameFilesJSON(t, e.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("Go subject validation added: %+v", e)
	}
	if err := schema.Validate(result.StructuredContent); err == nil {
		t.Fatal("strict RuntimeState schema relaxed")
	}
}

func TestScenarioStopMCPUnknownResponses(t *testing.T) {
	ctx, session, store := scenarioStopSession(t)
	var responseMu sync.Mutex
	var status int
	var body, action string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responseMu.Lock()
		status, body, action := status, body, action
		responseMu.Unlock()
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/__zeta/api/scenarios/stop" {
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
		{201, stoppedState, "", "UNEXPECTED_HTTP_STATUS"},
		{204, "", "", "UNEXPECTED_HTTP_STATUS"},
		{307, `{"future":null}`, "", "UNEXPECTED_HTTP_STATUS"},
		{404, `{"error":{"code":"NOT_FOUND","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
		{409, `{"error":{"code":"MAPPING_ID_CONFLICT","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
		{413, `{"error":{"code":"FILE_TOO_LARGE","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
		{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
		{422, `{"error":{"code":"INVALID_MAPPING","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
		{200, "{", "", "INVALID_HTTP_RESPONSE"},
		{500, `{"future":null}`, "", "INVALID_HTTP_RESPONSE"},
		{0, "", "disconnect", "HTTP_TRANSPORT_ERROR"},
		{200, "x", "overflow", "RESPONSE_TOO_LARGE"},
	} {
		responseMu.Lock()
		status, body, action = tt.status, tt.body, tt.action
		responseMu.Unlock()
		before := calls.Load()
		result := call(t, ctx, session, "scenario_stop", map[string]any{"host": "qa"})
		e := scenarioEnvelope(t, result)
		if e.Outcome != "unknown" || e.AdapterError == nil || e.AdapterError.Code != tt.code || calls.Load() != before+1 {
			t.Fatalf("ambiguous stop changed/retried: %+v", e)
		}
		if status == 0 && e.HTTPStatus != nil || status != 0 && (e.HTTPStatus == nil || *e.HTTPStatus != status) {
			t.Fatalf("known status lost: %+v", e)
		}
		if strings.HasPrefix(body, "{") && body != "{" && !sameFilesJSON(t, e.Data, body) {
			t.Fatalf("parseable error body lost: %s", e.Data)
		}
	}
}

func TestScenarioStopCancellationOutcome(t *testing.T) {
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
			response, adapterError := client.StopScenario(ctx, endpoint.URL)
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
