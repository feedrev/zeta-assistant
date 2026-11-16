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
	journalEventID         = "22222222-2222-4222-8222-222222222222"
	journalUnmatchedDetail = `{"id":"22222222-2222-4222-8222-222222222222","timestamp":"2026-10-25T10:00:00Z","scenario":"deleted","noScenario":false,"method":"POST","url":"/demo?token=%5BREDACTED%5D","status":404,"matched":false,"request":{"timestamp":"2026-10-25T10:00:00Z","method":"POST","url":"/demo?token=%5BREDACTED%5D","headers":{"Authorization":["[REDACTED]"],"X-Multi":["one","two"]},"body":"[REDACTED]"},"response":{"status":500,"headers":{"Content-Type":["text/plain;charset=utf-8"]},"body":"[REDACTED]"}}`
	journalMinimalDetail   = `{"id":"22222222-2222-4222-8222-222222222222","timestamp":"2026-10-25T10:00:00Z","noScenario":true,"matched":false,"request":{"timestamp":"2026-10-25T10:00:00Z","headers":{}},"response":{}}`
)

const journalMatchedDetail = `{"id":"22222222-2222-4222-8222-222222222222","timestamp":"2026-10-25T10:00:00Z","scenario":"deleted","noScenario":false,"method":"POST","url":"/demo?token=%5BREDACTED%5D","status":200,"matched":true,"request":{"timestamp":"2026-10-25T10:00:00Z","method":"POST","url":"/demo?token=%5BREDACTED%5D","headers":{"Authorization":["[REDACTED]"],"X-Multi":["one","two"]},"body":"{\"token\":\"[REDACTED]\",\"visible\":\"кириллица\"}\r\n"},"response":{"status":200,"headers":{"X-Multi":["one","two"]},"body":"BOM:\ufeff\r\n%5BREDACTED%5D","fault":"EMPTY_RESPONSE"},"mapping":{"id":"11111111-1111-4111-8111-111111111111","definition":{"id":"11111111-1111-4111-8111-111111111111","uuid":"11111111-1111-4111-8111-111111111111","persistent":false,"priority":7,"request":{"method":"POST","url":"/original"},"response":{"base64Body":"eHl6","bodyFileName":"shared/old.txt"},"future":{"number":9007199254740993,"values":[null,false,{},[]]}},"file":{"path":"deleted/mappings/old.json","available":false}}}`

func journalGetSession(t *testing.T) (context.Context, *mcp.ClientSession, *config.Store) {
	t.Helper()
	client := api.NewClient()
	t.Cleanup(client.Close)
	return toolSession(t, func(server *mcp.Server, store *config.Store) { RegisterJournalGet(server, store, client) })
}

func TestJournalGetPublishedSchemas(t *testing.T) {
	ctx, session, _ := journalGetSession(t)
	result, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 1 || result.Tools[0].Name != "journal_get" {
		t.Fatalf("detail missing: %+v", result)
	}
	tool := result.Tools[0]
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint {
		t.Fatalf("read annotations: %+v", tool.Annotations)
	}
	if !strings.Contains(tool.Description, "journal_list") {
		t.Fatal("event id source missing from description")
	}
	for side, value := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
		var expected any
		if err := json.Unmarshal(mustLoadSchema("journal_get."+side+".json"), &expected); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(value, expected) {
			t.Fatalf("published %s schema differs", side)
		}
		resolveToolSchema(t, value)
	}
}

func TestJournalGetInputSchema(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("journal_get.input.json"))
	for _, id := range []string{journalEventID, "ABCDEFAB-CDEF-ABCD-EFAB-CDEFABCDEFAB", "00000000-0000-0000-0000-000000000000"} {
		for _, host := range []string{"", "qa"} {
			args := map[string]any{"id": id}
			if host != "" {
				args["host"] = host
			}
			if err := schema.Validate(args); err != nil {
				t.Errorf("full UUID rejected: %q %v", id, err)
			}
		}
	}
	for _, id := range []string{"", "2222", "22222222222242228222222222222222", "{" + journalEventID + "}", "urn:uuid:" + journalEventID, " " + journalEventID, journalEventID + " ", "/requests/" + journalEventID, journalEventID + "?x=1", "abcdefag-cdef-abcd-efab-cdefabcdefab", "22222222-2222-4222-8222-22222222222Z"} {
		if err := schema.Validate(map[string]any{"id": id}); err == nil {
			t.Errorf("invalid UUID accepted: %q", id)
		}
	}
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"host":"qa"}`, `{"id":null}`, `{"id":1}`,
		`{"id":"22222222-2222-4222-8222-222222222222","host":null}`,
		`{"id":"22222222-2222-4222-8222-222222222222","host":""}`,
		`{"id":"22222222-2222-4222-8222-222222222222","scenario":"demo"}`,
		`{"id":"22222222-2222-4222-8222-222222222222","includeBody":true}`,
		`{"id":"22222222-2222-4222-8222-222222222222","mappingId":"other"}`,
		`{"id":"22222222-2222-4222-8222-222222222222","path":"file"}`,
	} {
		if err := validateSchemaJSON(t, schema, raw); err == nil {
			t.Errorf("invalid input accepted: %s", raw)
		}
	}
}

func TestJournalGetOutputSchema(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("journal_get.output.json"))
	noFile := strings.Replace(journalMatchedDetail, `,"file":{"path":"deleted/mappings/old.json","available":false}`, "", 1)
	var noMapping map[string]any
	if err := json.Unmarshal([]byte(journalMatchedDetail), &noMapping); err != nil {
		t.Fatal(err)
	}
	delete(noMapping, "mapping")
	withoutMapping, err := json.Marshal(noMapping)
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{journalMatchedDetail, journalUnmatchedDetail, journalMinimalDetail, noFile, string(withoutMapping), strings.Replace(journalMatchedDetail, `"available":false`, `"available":true`, 1)} {
		if err := validateSchemaJSON(t, schema, schemaSuccess(data)); err != nil {
			t.Fatalf("documented detail rejected: %v", err)
		}
	}
	for _, data := range []string{
		"null", `{}`,
		strings.Replace(journalMinimalDetail, `"request":{"timestamp":"2026-10-25T10:00:00Z","headers":{}},`, "", 1),
		strings.Replace(journalMinimalDetail, `,"response":{}`, "", 1),
		strings.Replace(journalMinimalDetail, `"headers":{}`, `"headers":{"X-Test":"string"}`, 1),
		strings.Replace(journalMinimalDetail, `"noScenario":true`, `"noScenario":true,"scenario":"demo"`, 1),
		strings.Replace(journalMatchedDetail, `"matched":true`, `"matched":false`, 1),
		strings.Replace(journalMatchedDetail, `"definition":`, `"nativeStubMapping":`, 1),
		strings.Replace(journalMatchedDetail, `"available":false`, `"available":null`, 1),
		strings.Replace(journalUnmatchedDetail, `"body":"[REDACTED]"`, `"body":{}`, 1),
		strings.TrimSuffix(journalMinimalDetail, "}") + `,"summary":{}}`,
	} {
		if err := validateSchemaJSON(t, schema, schemaSuccess(data)); err == nil {
			t.Errorf("invalid detail accepted: %s", data)
		}
	}
	if err := validateSchemaJSON(t, schema, createEnvelopeJSON(204, "success", "null")); err == nil {
		t.Fatal("detail accepted 204")
	}
}

func TestJournalGetLocalErrorsBeforeHTTP(t *testing.T) {
	ctx, session, store := journalGetSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"host":"missing"}`, `{"id":null}`,
		`{"id":"short","host":"missing"}`,
		`{"id":"22222222222242228222222222222222","host":"missing"}`,
		`{"id":"22222222-2222-4222-8222-222222222222","includeBody":true,"host":"missing"}`,
		`{"id":"22222222-2222-4222-8222-222222222222","path":"other","host":"qa"}`,
		`{"id":"22222222-2222-4222-8222-222222222222","host":null}`,
		`{"id":"22222222-2222-4222-8222-222222222222","host":" "}`,
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "journal_get", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		e := scenarioEnvelope(t, result)
		if e.Outcome != "error" || e.AdapterError == nil || e.AdapterError.Code != "INVALID_ARGUMENT" || e.Host != nil || e.HTTPStatus != nil || string(e.Data) != "null" {
			t.Fatalf("invalid id reached host/HTTP: %s %+v", raw, e)
		}
	}
	omitted, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "journal_get"})
	if err != nil {
		t.Fatal(err)
	}
	if e := scenarioEnvelope(t, omitted); e.AdapterError == nil || e.AdapterError.Code != "INVALID_ARGUMENT" || e.Host != nil {
		t.Fatalf("omitted id reached host: %+v", e)
	}
	for _, tt := range []struct{ host, code string }{{"", "NO_CURRENT_HOST"}, {"missing", "HOST_NOT_FOUND"}} {
		args := map[string]any{"id": journalEventID}
		if tt.host != "" {
			args["host"] = tt.host
		}
		e := scenarioEnvelope(t, call(t, ctx, session, "journal_get", args))
		if e.Outcome != "error" || e.AdapterError == nil || e.AdapterError.Code != tt.code || e.Host != nil || e.HTTPStatus != nil {
			t.Fatalf("host error: %+v", e)
		}
	}
	breakConfig(t)
	e := scenarioEnvelope(t, call(t, ctx, session, "journal_get", map[string]any{"id": journalEventID, "host": "qa"}))
	if e.AdapterError == nil || e.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 {
		t.Fatalf("storage failure dispatched: %+v", e)
	}
}

func TestJournalGetBothHostsAndFullJSONWithoutConfigWrites(t *testing.T) {
	ctx, session, store := journalGetSession(t)
	var prefix, id, body string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" || r.URL.Path != prefix+"/requests/"+id || r.URL.RawQuery != "" {
			t.Errorf("hidden list/file/clear/stop/activate: %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Accept") != "application/json" || len(r.Header.Values("X-Zeta-Request")) != 0 || len(r.Header.Values("Content-Type")) != 0 {
			t.Errorf("read headers: %v", r.Header)
		}
		fmt.Fprint(w, body)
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
	before := readConfig(t)
	t.Cleanup(func() {
		if string(readConfig(t)) != string(before) {
			t.Error("HTTP reads changed configuration")
		}
	})
	for _, host := range []string{"", "public"} {
		prefix = "/__admin/zeta/api"
		alias := "admin"
		if host != "" {
			prefix = "/__zeta/api"
			alias = host
		}
		for _, tt := range []struct{ id, body string }{
			{journalEventID, journalMatchedDetail},
			{"ABCDEFAB-CDEF-ABCD-EFAB-CDEFABCDEFAB", strings.Replace(journalUnmatchedDetail, journalEventID, "abcdefab-cdef-abcd-efab-cdefabcdefab", 1)},
			{journalEventID, journalMinimalDetail},
			{journalEventID, strings.Replace(journalMatchedDetail, `"available":false`, `"available":true`, 1)},
			{journalEventID, strings.Replace(journalMatchedDetail, `,"file":{"path":"deleted/mappings/old.json","available":false}`, "", 1)},
		} {
			id, body = tt.id, tt.body
			args := map[string]any{"id": id}
			if host != "" {
				args["host"] = host
			}
			before := calls.Load()
			result := call(t, ctx, session, "journal_get", args)
			e := scenarioEnvelope(t, result)
			if e.Outcome != "success" || e.Host == nil || *e.Host != alias || e.HTTPStatus == nil || *e.HTTPStatus != 200 || e.AdapterError != nil || !sameFilesJSON(t, e.Data, body) || calls.Load() != before+1 {
				t.Fatalf("detail changed/followed/stored: %+v", e)
			}
			if err := resolveToolSchema(t, mustLoadSchema("journal_get.output.json")).Validate(result.StructuredContent); err != nil {
				t.Fatal(err)
			}
			if body == journalMatchedDetail && !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
				t.Fatal("native definition integer precision lost")
			}
		}
	}
	settings, err := store.GetSettings(ctx)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "admin" {
		t.Fatalf("explicit host changed selection: %+v %v", settings, err)
	}
}

func TestJournalGetErrorsAndRawJSON(t *testing.T) {
	ctx, session, store := journalGetSession(t)
	var responseMu sync.Mutex
	var status int
	var body, action string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responseMu.Lock()
		status, body, action := status, body, action
		responseMu.Unlock()
		calls.Add(1)
		if r.Method != "GET" || r.URL.Path != "/__zeta/api/requests/"+journalEventID {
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
		if status != 204 {
			fmt.Fprint(w, body)
		}
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	schema := resolveToolSchema(t, mustLoadSchema("journal_get.output.json"))
	for _, tt := range []struct {
		status             int
		body, action, code string
	}{
		{400, `{"error":{"code":"INVALID_REQUEST","message":"Invalid request UUID"}}`, "", ""},
		{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, "", ""},
		{404, `{"error":{"code":"NOT_FOUND","message":"Request no longer exists in the journal"}}`, "", ""},
		{500, `{"error":{"code":"INTERNAL_ERROR","message":"Unable to process the workspace request"}}`, "", ""},
		{201, `{}`, "", "UNEXPECTED_HTTP_STATUS"},
		{204, "", "", "UNEXPECTED_HTTP_STATUS"},
		{307, `{"future":null}`, "", "UNEXPECTED_HTTP_STATUS"},
		{413, `{"error":{"code":"FILE_TOO_LARGE","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
		{200, "{", "", "INVALID_HTTP_RESPONSE"},
		{500, `{"future":null}`, "", "INVALID_HTTP_RESPONSE"},
		{0, "", "disconnect", "HTTP_TRANSPORT_ERROR"},
		{200, "x", "overflow", "RESPONSE_TOO_LARGE"},
	} {
		responseMu.Lock()
		status, body, action = tt.status, tt.body, tt.action
		responseMu.Unlock()
		before := calls.Load()
		result := call(t, ctx, session, "journal_get", map[string]any{"id": journalEventID, "host": "qa"})
		e := scenarioEnvelope(t, result)
		if e.Outcome != "error" || calls.Load() != before+1 || tt.code == "" && e.AdapterError != nil || tt.code != "" && (e.AdapterError == nil || e.AdapterError.Code != tt.code) {
			t.Fatalf("read error changed/retried: %+v", e)
		}
		if status == 0 && e.HTTPStatus != nil || status != 0 && (e.HTTPStatus == nil || *e.HTTPStatus != status) {
			t.Fatalf("known status lost: %+v", e)
		}
		if strings.HasPrefix(body, "{") && body != "{" && !sameFilesJSON(t, e.Data, body) {
			t.Fatalf("error JSON lost: %s", e.Data)
		}
		if tt.code == "" {
			if err := schema.Validate(result.StructuredContent); err != nil {
				t.Fatal(err)
			}
		}
	}
	responseMu.Lock()
	action = ""
	status = 200
	body = `{"future":9007199254740993,"mapping":{"definition":{"custom":true}}}`
	responseMu.Unlock()
	result := call(t, ctx, session, "journal_get", map[string]any{"id": journalEventID, "host": "qa"})
	e := scenarioEnvelope(t, result)
	if e.Outcome != "success" || !sameFilesJSON(t, e.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("Go subject validation or precision loss: %+v", e)
	}
	if err := schema.Validate(result.StructuredContent); err == nil {
		t.Fatal("strict detail schema relaxed")
	}
	responseMu.Lock()
	status = 500
	body = `{"error":{"code":"INTERNAL_ERROR","message":"failed"},"precise":9007199254740993}`
	responseMu.Unlock()
	result = call(t, ctx, session, "journal_get", map[string]any{"id": journalEventID, "host": "qa"})
	e = scenarioEnvelope(t, result)
	if e.Outcome != "error" || !sameFilesJSON(t, e.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("raw error/precision changed: %+v", e)
	}
}

func TestJournalGetCancellationOutcome(t *testing.T) {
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
			response, adapterError := client.GetJournal(ctx, endpoint.URL, journalEventID)
			result, err := apiReadResult("qa", response, adapterError)
			if err != nil {
				t.Fatal(err)
			}
			envelope := scenarioEnvelope(t, result)
			outcome := "error"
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
