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

func journalClearSession(t *testing.T) (context.Context, *mcp.ClientSession, *config.Store) {
	t.Helper()
	client := api.NewClient()
	t.Cleanup(client.Close)
	return toolSession(t, func(server *mcp.Server, store *config.Store) { RegisterJournalClear(server, store, client) })
}

func TestJournalClearPublishedSchemas(t *testing.T) {
	ctx, session, _ := journalClearSession(t)
	result, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 1 || result.Tools[0].Name != "journal_clear" {
		t.Fatalf("clear missing: %+v", result)
	}
	tool := result.Tools[0]
	if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint || tool.Annotations.IdempotentHint || tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint {
		t.Fatalf("annotations: %+v", tool.Annotations)
	}
	for side, value := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
		var expected any
		if err := json.Unmarshal(mustLoadSchema("journal_clear."+side+".json"), &expected); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(value, expected) {
			t.Fatalf("published %s schema differs", side)
		}
		resolveToolSchema(t, value)
	}
}

func TestJournalClearInputSchema(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("journal_clear.input.json"))
	for _, host := range []string{"", "qa"} {
		for _, valid := range []bool{false, true} {
			for _, args := range []map[string]any{{"scenario": "history"}, {"noScenario": true}} {
				if host != "" {
					args["host"] = host
				}
				if !valid {
					args["scenario"] = "history"
					args["noScenario"] = true
				}
				if err := schema.Validate(args); (err == nil) != valid {
					t.Errorf("filter xor changed: %v valid=%v err=%v", args, valid, err)
				}
			}
		}
	}
	// JournalScenarioFilter имеет собственные правила, отличные от WorkspacePath.
	// Случаи с переводами строк сохраняют буквальную семантику точки ECMA в OpenAPI.
	for _, scenario := range []string{"old/removed", "C:history", " parent/name ", " ", "...", "a..b", "\t", "\u0001", "\u007f", "a\n/..", "a\u2028/..", "a/.\n", "группа/старый %2F + & #", strings.Repeat("a", 4096), strings.Repeat("😀", 4096)} {
		if err := schema.Validate(map[string]any{"scenario": scenario}); err != nil {
			t.Errorf("valid historical filter rejected: %q %v", scenario, err)
		}
	}
	for _, scenario := range []string{"", "/old", "old/", "a//b", ".", "..", "./old", "../old", "a/./b", "a/../b", "a\\b", "a\u0000b", strings.Repeat("a", 4097), strings.Repeat("😀", 4097)} {
		if err := schema.Validate(map[string]any{"scenario": scenario}); err == nil {
			t.Errorf("invalid historical filter accepted: %q", scenario)
		}
	}
	for _, raw := range []string{
		`{}`, `{"host":"qa"}`, `null`, `[]`,
		`{"noScenario":false}`, `{"noScenario":"true"}`, `{"noScenario":1}`, `{"noScenario":null}`,
		`{"scenario":null}`, `{"scenario":1}`, `{"scenario":"","noScenario":true}`,
		`{"scenario":"old","noScenario":false}`, `{"scenario":"old","noScenario":true,"host":"qa"}`,
		`{"scenario":"old","host":null}`, `{"scenario":"old","host":""}`,
		`{"noScenario":true,"unmatched":true}`, `{"scenario":"old","limit":1}`,
		`{"scenario":"old","offset":0}`, `{"noScenario":true,"all":true}`,
		`{"scenario":"old","path":"old"}`, `{"noScenario":true,"headers":{}}`,
	} {
		if err := validateSchemaJSON(t, schema, raw); err == nil {
			t.Errorf("invalid clear input accepted: %s", raw)
		}
	}
}

func TestJournalClearOutputSchema(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("journal_clear.output.json"))
	if err := validateSchemaJSON(t, schema, createEnvelopeJSON(204, "success", "null")); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		createEnvelopeJSON(200, "success", "null"), createEnvelopeJSON(201, "success", "null"),
		createEnvelopeJSON(204, "success", `{}`), createEnvelopeJSON(204, "success", `{"count":0}`),
		createEnvelopeJSON(500, "error", `{"error":{"code":"IO_ERROR","message":"bad"}}`),
		createEnvelopeJSON(500, "error", `{"error":{"code":"INTERNAL_ERROR","message":"bad"},"state":{}}`),
		createEnvelopeJSON(500, "error", `{"error":{"code":"INTERNAL_ERROR","message":"bad"},"cleared":false}`),
	} {
		if err := validateSchemaJSON(t, schema, raw); err == nil {
			t.Errorf("invalid response accepted: %s", raw)
		}
	}
	for _, raw := range []string{
		`{"host":null,"httpStatus":null,"outcome":"error","data":null,"adapterError":{"code":"INVALID_ARGUMENT","message":"bad"}}`,
		`{"host":"qa","httpStatus":500,"outcome":"unknown","data":null,"adapterError":{"code":"HTTP_TIMEOUT","message":"lost"}}`,
		`{"host":"qa","httpStatus":404,"outcome":"unknown","data":{"error":{"code":"NOT_FOUND","message":"unexpected"}},"adapterError":{"code":"UNEXPECTED_HTTP_STATUS","message":"unexpected"}}`,
	} {
		if err := validateSchemaJSON(t, schema, raw); err != nil {
			t.Fatal(err)
		}
	}
}

func TestJournalClearLocalErrorsBeforeHTTP(t *testing.T) {
	ctx, session, store := journalClearSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"host":"missing"}`,
		`{"scenario":"old","noScenario":true,"host":"missing"}`,
		`{"noScenario":false,"host":"missing"}`, `{"scenario":"../old","host":"missing"}`,
		`{"scenario":"","host":"qa"}`, `{"noScenario":"true","host":"qa"}`,
		`{"scenario":"old","unmatched":true,"host":"qa"}`,
		`{"noScenario":true,"host":null}`, `{"scenario":"old","host":" "}`,
		`{"scenario":"old","url":"http://example.test","host":"qa"}`,
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "journal_clear", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		e := scenarioEnvelope(t, result)
		if e.Outcome != "error" || e.AdapterError == nil || e.AdapterError.Code != "INVALID_ARGUMENT" || e.Host != nil || e.HTTPStatus != nil || string(e.Data) != "null" {
			t.Fatalf("invalid filter reached host/HTTP: %s %+v", raw, e)
		}
	}
	for _, tt := range []struct{ host, code string }{{"", "NO_CURRENT_HOST"}, {"missing", "HOST_NOT_FOUND"}} {
		args := map[string]any{"noScenario": true}
		if tt.host != "" {
			args["host"] = tt.host
		}
		e := scenarioEnvelope(t, call(t, ctx, session, "journal_clear", args))
		if e.Outcome != "error" || e.AdapterError == nil || e.AdapterError.Code != tt.code || e.Host != nil || e.HTTPStatus != nil {
			t.Fatalf("host failure changed: %+v", e)
		}
	}
	breakConfig(t)
	e := scenarioEnvelope(t, call(t, ctx, session, "journal_clear", map[string]any{"scenario": "old", "host": "qa"}))
	if e.AdapterError == nil || e.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 || e.Host != nil || e.HTTPStatus != nil {
		t.Fatalf("local storage error dispatched: %+v", e)
	}
}

func TestJournalClearBothHostsAndPrefixes(t *testing.T) {
	ctx, session, store := journalClearSession(t)
	var prefix, filter, value string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "DELETE" || r.URL.Path != prefix+"/requests" {
			t.Errorf("hidden GET/stop/activate: %s %s", r.Method, r.URL)
		}
		q := r.URL.Query()
		if len(q) != 1 || len(q[filter]) != 1 || q[filter][0] != value {
			t.Errorf("query changed: %s", r.URL.RawQuery)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 || r.ContentLength != 0 {
			t.Errorf("body: %q %v", body, err)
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
		w.WriteHeader(204)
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
		for _, scenario := range []string{"историческая группа/удалённый %2F + & #", " parent/name ", ""} {
			args := map[string]any{}
			filter = "scenario"
			value = scenario
			if scenario != "" {
				args["scenario"] = scenario
			} else {
				filter = "noScenario"
				value = "true"
				args["noScenario"] = true
			}
			if host != "" {
				args["host"] = host
			}
			before := calls.Load()
			result := call(t, ctx, session, "journal_clear", args)
			e := scenarioEnvelope(t, result)
			if e.Outcome != "success" || e.Host == nil || *e.Host != alias || e.HTTPStatus == nil || *e.HTTPStatus != 204 || string(e.Data) != "null" || e.AdapterError != nil || calls.Load() != before+1 {
				t.Fatalf("clear result: %+v", e)
			}
		}
	}
	settings, err := store.GetSettings(ctx)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "admin" {
		t.Fatalf("explicit host changed current: %+v %v", settings, err)
	}
}

func TestJournalClearHistoricalAttributionPreservesRuntime(t *testing.T) {
	ctx, session, store := journalClearSession(t)
	activeScenario := "live"
	mappings := `{"live/mappings/a.json":"installed"}`
	workspace := `{"live/mappings/a.json":"file"}`
	journal := map[string]*string{"live-request": new("live"), "old-request": new("deleted-scenario"), "unattributed": nil}
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "DELETE" || r.URL.Path != "/__zeta/api/requests" {
			t.Errorf("unexpected runtime/workspace operation: %s %s", r.Method, r.URL)
			w.WriteHeader(500)
			return
		}
		q := r.URL.Query()
		if len(q) != 1 {
			t.Errorf("ambiguous filter: %s", r.URL.RawQuery)
			w.WriteHeader(400)
			return
		}
		for id, scenario := range journal {
			if q.Get("noScenario") == "true" && scenario == nil || q.Get("scenario") != "" && scenario != nil && *scenario == q.Get("scenario") {
				delete(journal, id)
			}
		}
		w.WriteHeader(204)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{{"noScenario": true}, {"scenario": "deleted-scenario"}, {"scenario": "deleted-scenario"}} {
		args["host"] = "qa"
		before := calls.Load()
		e := scenarioEnvelope(t, call(t, ctx, session, "journal_clear", args))
		if e.Outcome != "success" || string(e.Data) != "null" || calls.Load() != before+1 {
			t.Fatalf("clear empty/history changed/retried: %+v", e)
		}
		if _, exists := journal["unattributed"]; exists {
			t.Fatal("noScenario did not select historical unattributed records")
		}
	}
	if len(journal) != 1 || journal["live-request"] == nil || activeScenario != "live" || mappings != `{"live/mappings/a.json":"installed"}` || workspace != `{"live/mappings/a.json":"file"}` {
		t.Fatalf("runtime/files or wrong historical segment changed: %v", journal)
	}
}

func TestJournalClearDocumentedErrorsAndRawJSON(t *testing.T) {
	ctx, session, store := journalClearSession(t)
	var status int
	var body string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "DELETE" || r.URL.Path != "/__zeta/api/requests" {
			t.Errorf("hidden request: %s %s", r.Method, r.URL)
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	schema := resolveToolSchema(t, mustLoadSchema("journal_clear.output.json"))
	for _, tt := range []struct {
		status int
		body   string
	}{
		{400, `{"error":{"code":"INVALID_REQUEST","message":"invalid filter"}}`},
		{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`},
		{500, `{"error":{"code":"INTERNAL_ERROR","message":"Unable to process the workspace request"}}`},
	} {
		status, body = tt.status, tt.body
		before := calls.Load()
		result := call(t, ctx, session, "journal_clear", map[string]any{"noScenario": true, "host": "qa"})
		e := scenarioEnvelope(t, result)
		if e.Outcome != "error" || e.HTTPStatus == nil || *e.HTTPStatus != status || e.AdapterError != nil || !sameFilesJSON(t, e.Data, body) || calls.Load() != before+1 {
			t.Fatalf("documented error changed/retried: %+v", e)
		}
		if err := schema.Validate(result.StructuredContent); err != nil {
			t.Fatalf("documented error rejected: %s %v", body, err)
		}
	}
	status = 500
	body = `{"error":{"code":"INTERNAL_ERROR","message":"ошибка"},"precise":9007199254740993,"future":{"items":[null,false,{},[]]}}`
	result := call(t, ctx, session, "journal_clear", map[string]any{"scenario": "old", "host": "qa"})
	e := scenarioEnvelope(t, result)
	if e.Outcome != "error" || !sameFilesJSON(t, e.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("raw error/precision changed: %+v", e)
	}
	if err := schema.Validate(result.StructuredContent); err == nil {
		t.Fatal("strict error schema relaxed")
	}
}

func TestJournalClearMCPUnknownResponses(t *testing.T) {
	ctx, session, store := journalClearSession(t)
	var responseMu sync.Mutex
	var status int
	var body, action string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responseMu.Lock()
		status, body, action := status, body, action
		responseMu.Unlock()
		calls.Add(1)
		if r.Method != "DELETE" || r.URL.Path != "/__zeta/api/requests" {
			t.Errorf("hidden operation: %s %s", r.Method, r.URL)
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
		{200, `{"count":0}`, "", "UNEXPECTED_HTTP_STATUS"},
		{201, `{}`, "", "UNEXPECTED_HTTP_STATUS"},
		{307, `{"future":null}`, "", "UNEXPECTED_HTTP_STATUS"},
		{404, `{"error":{"code":"NOT_FOUND","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
		{409, `{"error":{"code":"ALREADY_EXISTS","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
		{500, "{", "", "INVALID_HTTP_RESPONSE"},
		{500, `{"future":null}`, "", "INVALID_HTTP_RESPONSE"},
		{0, "", "disconnect", "HTTP_TRANSPORT_ERROR"},
		{500, "x", "overflow", "RESPONSE_TOO_LARGE"},
	} {
		responseMu.Lock()
		status, body, action = tt.status, tt.body, tt.action
		responseMu.Unlock()
		before := calls.Load()
		result := call(t, ctx, session, "journal_clear", map[string]any{"noScenario": true, "host": "qa"})
		e := scenarioEnvelope(t, result)
		if e.Outcome != "unknown" || e.AdapterError == nil || e.AdapterError.Code != tt.code || calls.Load() != before+1 {
			t.Fatalf("ambiguous clear changed/retried: %+v", e)
		}
		if status == 0 && e.HTTPStatus != nil || status != 0 && (e.HTTPStatus == nil || *e.HTTPStatus != status) {
			t.Fatalf("known status lost: %+v", e)
		}
		if strings.HasPrefix(body, "{") && body != "{" && !sameFilesJSON(t, e.Data, body) {
			t.Fatalf("parseable body lost: %s", e.Data)
		}
	}
}

func TestJournalClearCancellationOutcome(t *testing.T) {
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
			response, adapterError := client.ClearJournal(ctx, endpoint.URL, new("historical"), false)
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
