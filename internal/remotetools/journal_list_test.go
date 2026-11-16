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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	journalSummaryAttributed   = `{"id":"22222222-2222-4222-8222-222222222222","timestamp":"2026-10-25T10:00:00Z","scenario":"deleted","noScenario":false,"matched":false}`
	journalSummaryUnattributed = `{"id":"33333333-3333-4333-8333-333333333333","timestamp":"2026-10-25T10:00:01Z","noScenario":true,"method":"GET","url":"/old?token=%5BREDACTED%5D","status":404,"matched":false}`
	journalListPage            = `{"requests":[` + journalSummaryAttributed + `,` + journalSummaryUnattributed + `],"hasMore":true,"total":3,"limit":50,"offset":0,"scenarios":["deleted","other"]}`
	journalListEmpty           = `{"requests":[],"hasMore":false,"total":3,"limit":100,"offset":1000000,"scenarios":["deleted","other"]}`
)

func journalListSession(t *testing.T) (context.Context, *mcp.ClientSession, *config.Store) {
	t.Helper()
	client := api.NewClient()
	t.Cleanup(client.Close)
	return toolSession(t, func(server *mcp.Server, store *config.Store) { RegisterJournalList(server, store, client) })
}

func TestJournalListPublishedSchemas(t *testing.T) {
	ctx, session, _ := journalListSession(t)
	result, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 1 || result.Tools[0].Name != "journal_list" {
		t.Fatalf("list missing: %+v", result)
	}
	tool := result.Tools[0]
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint {
		t.Fatalf("read annotations: %+v", tool.Annotations)
	}
	for side, value := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
		var expected any
		if err := json.Unmarshal(mustLoadSchema("journal_list."+side+".json"), &expected); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(value, expected) {
			t.Fatalf("published %s schema differs", side)
		}
		resolveToolSchema(t, value)
	}
}

func TestJournalListInputSchema(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("journal_list.input.json"))
	for _, raw := range []string{
		`{}`, `{"host":"qa"}`, `{"scenario":"historical"}`, `{"noScenario":true}`,
		`{"unmatched":false}`, `{"unmatched":true}`, `{"limit":1,"offset":0}`, `{"limit":100,"offset":1000000}`,
		`{"scenario":"удалённый/старый %2F + & #","unmatched":false,"limit":50,"offset":1,"host":"qa"}`,
	} {
		if err := validateSchemaJSON(t, schema, raw); err != nil {
			t.Errorf("valid list input rejected: %s %v", raw, err)
		}
	}
	for _, raw := range []string{
		`null`, `[]`, `{"scenario":"old","noScenario":true}`, `{"scenario":"old","noScenario":false}`,
		`{"noScenario":false}`, `{"noScenario":"true"}`, `{"scenario":""}`, `{"scenario":null}`,
		`{"scenario":"../old"}`, `{"scenario":"a//b"}`, `{"unmatched":"false"}`, `{"unmatched":null}`,
		`{"limit":0}`, `{"limit":101}`, `{"limit":1.5}`, `{"limit":"50"}`, `{"limit":null}`,
		`{"offset":-1}`, `{"offset":1000001}`, `{"offset":0.5}`, `{"offset":"0"}`, `{"offset":null}`,
		`{"host":null}`, `{"host":""}`, `{"id":"request-id"}`, `{"includeBody":true}`, `{"all":true}`,
	} {
		if err := validateSchemaJSON(t, schema, raw); err == nil {
			t.Errorf("invalid list input accepted: %s", raw)
		}
	}
	var list, clear map[string]any
	if err := json.Unmarshal(mustLoadSchema("journal_list.input.json"), &list); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(mustLoadSchema("journal_clear.input.json"), &clear); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(list["$defs"], clear["$defs"]) {
		t.Fatal("JournalScenarioFilter changed instead of reuse")
	}
}

func TestJournalListOutputSchema(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("journal_list.output.json"))
	for _, data := range []string{
		journalListPage, journalListEmpty,
		`{"requests":[],"hasMore":false,"total":0,"limit":50,"offset":0,"scenarios":[]}`,
	} {
		if err := validateSchemaJSON(t, schema, schemaSuccess(data)); err != nil {
			t.Fatalf("valid page rejected: %s %v", data, err)
		}
	}
	// Эти поля исходного API необязательны и не должны стать обязательными в Go/SDK.
	minimalNoScenario := `{"id":"22222222-2222-4222-8222-222222222222","timestamp":"2026-10-25T10:00:00Z","noScenario":true,"matched":false}`
	page := `{"requests":[` + minimalNoScenario + `],"hasMore":false,"total":1,"limit":1,"offset":0,"scenarios":[]}`
	if err := validateSchemaJSON(t, schema, schemaSuccess(page)); err != nil {
		t.Fatal(err)
	}
	for _, summary := range []string{
		strings.Replace(journalSummaryAttributed, `"scenario":"deleted",`, "", 1),
		strings.Replace(journalSummaryUnattributed, `"noScenario":true`, `"noScenario":true,"scenario":"old"`, 1),
		strings.Replace(journalSummaryAttributed, `"timestamp":"2026-10-25T10:00:00Z",`, "", 1),
		strings.Replace(journalSummaryAttributed, `"matched":false`, `"matched":false,"method":null`, 1),
		strings.Replace(journalSummaryAttributed, `"22222222-2222-4222-8222-222222222222"`, `"short"`, 1),
		strings.TrimSuffix(journalSummaryAttributed, "}") + `,"request":{}}`,
	} {
		invalid := `{"requests":[` + summary + `],"hasMore":false,"total":1,"limit":1,"offset":0,"scenarios":[]}`
		if err := validateSchemaJSON(t, schema, schemaSuccess(invalid)); err == nil {
			t.Errorf("invalid summary accepted: %s", summary)
		}
	}
	for _, data := range []string{
		"null", `{}`,
		strings.Replace(journalListPage, `"total":3`, `"total":-1`, 1),
		strings.Replace(journalListPage, `"limit":50`, `"limit":101`, 1),
		strings.Replace(journalListPage, `"offset":0`, `"offset":1000001`, 1),
		strings.Replace(journalListPage, `["deleted","other"]`, `["deleted","deleted"]`, 1),
		strings.TrimSuffix(journalListPage, "}") + `,"state":{}}`,
	} {
		if err := validateSchemaJSON(t, schema, schemaSuccess(data)); err == nil {
			t.Errorf("invalid page accepted: %s", data)
		}
	}
	for _, count := range []int{100, 101} {
		items := make([]string, count)
		for i := range items {
			items[i] = minimalNoScenario
		}
		data := `{"requests":[` + strings.Join(items, ",") + `],"hasMore":false,"total":` + fmt.Sprint(count) + `,"limit":100,"offset":0,"scenarios":[]}`
		if err := validateSchemaJSON(t, schema, schemaSuccess(data)); (err == nil) != (count == 100) {
			t.Errorf("page bound %d: %v", count, err)
		}
	}
}

func TestJournalListLocalErrorsBeforeHTTP(t *testing.T) {
	ctx, session, store := journalListSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`null`, `[]`, `{"scenario":"old","noScenario":true,"host":"missing"}`,
		`{"noScenario":false,"host":"missing"}`, `{"limit":101,"host":"missing"}`,
		`{"offset":-1,"host":"missing"}`, `{"limit":1.5,"host":"qa"}`, `{"unmatched":"false","host":"qa"}`,
		`{"scenario":"../old","host":"missing"}`, `{"includeBody":true,"host":"qa"}`, `{"host":null}`, `{"host":" "}`,
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "journal_list", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		e := scenarioEnvelope(t, result)
		if e.Outcome != "error" || e.AdapterError == nil || e.AdapterError.Code != "INVALID_ARGUMENT" || e.Host != nil || e.HTTPStatus != nil || string(e.Data) != "null" {
			t.Fatalf("invalid input reached host/HTTP: %s %+v", raw, e)
		}
	}
	omitted, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "journal_list"})
	if err != nil {
		t.Fatal(err)
	}
	e := scenarioEnvelope(t, omitted)
	if e.AdapterError == nil || e.AdapterError.Code != "NO_CURRENT_HOST" || e.Host != nil || e.HTTPStatus != nil {
		t.Fatalf("omitted arguments changed defaults: %+v", e)
	}
	e = scenarioEnvelope(t, call(t, ctx, session, "journal_list", map[string]any{"host": "missing"}))
	if e.AdapterError == nil || e.AdapterError.Code != "HOST_NOT_FOUND" || e.Host != nil || e.HTTPStatus != nil {
		t.Fatalf("unknown host: %+v", e)
	}
	breakConfig(t)
	e = scenarioEnvelope(t, call(t, ctx, session, "journal_list", map[string]any{"host": "qa"}))
	if e.AdapterError == nil || e.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 {
		t.Fatalf("storage failure dispatched: %+v", e)
	}
}

func TestJournalListBothHostsAndOnePage(t *testing.T) {
	ctx, session, store := journalListSession(t)
	var prefix, body string
	var expected url.Values
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" || r.URL.Path != prefix+"/requests" {
			t.Errorf("hidden pagination/detail/clear/runtime: %s %s", r.Method, r.URL)
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || q.Encode() != expected.Encode() {
			t.Errorf("query changed: %s expected=%v err=%v", r.URL.RawQuery, expected, err)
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
	for _, host := range []string{"", "public"} {
		prefix = "/__admin/zeta/api"
		alias := "admin"
		if host != "" {
			prefix = "/__zeta/api"
			alias = host
		}
		for _, tt := range []struct {
			args  map[string]any
			query url.Values
			reply string
		}{
			{nil, url.Values{}, journalListPage},
			{map[string]any{}, url.Values{}, journalListPage},
			{map[string]any{"scenario": "удалённый/старый %2F + & #", "unmatched": false}, url.Values{"scenario": {"удалённый/старый %2F + & #"}, "unmatched": {"false"}}, journalListPage},
			{map[string]any{"noScenario": true, "unmatched": true}, url.Values{"noScenario": {"true"}, "unmatched": {"true"}}, journalListPage},
			{map[string]any{"limit": 100, "offset": 1000000}, url.Values{"limit": {"100"}, "offset": {"1000000"}}, journalListEmpty},
			{map[string]any{"limit": 1, "offset": 0}, url.Values{"limit": {"1"}, "offset": {"0"}}, `{"requests":[` + journalSummaryAttributed + `],"hasMore":true,"total":3,"limit":1,"offset":0,"scenarios":["deleted","other"]}`},
		} {
			expected, body = tt.query, tt.reply
			params := &mcp.CallToolParams{Name: "journal_list"}
			if tt.args != nil {
				params.Arguments = tt.args
			}
			if host != "" {
				args := map[string]any{"host": host}
				for k, v := range tt.args {
					args[k] = v
				}
				params.Arguments = args
			}
			before := calls.Load()
			result, err := session.CallTool(ctx, params)
			if err != nil {
				t.Fatal(err)
			}
			e := scenarioEnvelope(t, result)
			if e.Outcome != "success" || e.Host == nil || *e.Host != alias || e.HTTPStatus == nil || *e.HTTPStatus != 200 || e.AdapterError != nil || !sameFilesJSON(t, e.Data, body) || calls.Load() != before+1 {
				t.Fatalf("page transformed/followed: %+v", e)
			}
			if err := resolveToolSchema(t, mustLoadSchema("journal_list.output.json")).Validate(result.StructuredContent); err != nil {
				t.Fatal(err)
			}
		}
	}
	settings, err := store.GetSettings(ctx)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "admin" {
		t.Fatalf("explicit host changed current: %+v %v", settings, err)
	}
}

func TestJournalListErrorsAndRawJSON(t *testing.T) {
	ctx, session, store := journalListSession(t)
	var responseMu sync.Mutex
	var status int
	var body, action string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responseMu.Lock()
		status, body, action := status, body, action
		responseMu.Unlock()
		calls.Add(1)
		if r.Method != "GET" || r.URL.Path != "/__zeta/api/requests" {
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
	schema := resolveToolSchema(t, mustLoadSchema("journal_list.output.json"))
	for _, tt := range []struct {
		status             int
		body, action, code string
	}{
		{400, `{"error":{"code":"INVALID_REQUEST","message":"invalid filter"}}`, "", ""},
		{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, "", ""},
		{500, `{"error":{"code":"INTERNAL_ERROR","message":"Unable to process the workspace request"}}`, "", ""},
		{201, `{}`, "", "UNEXPECTED_HTTP_STATUS"},
		{204, "", "", "UNEXPECTED_HTTP_STATUS"},
		{307, `{"future":null}`, "", "UNEXPECTED_HTTP_STATUS"},
		{404, `{"error":{"code":"NOT_FOUND","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"},
		{200, "{", "", "INVALID_HTTP_RESPONSE"},
		{500, `{"future":null}`, "", "INVALID_HTTP_RESPONSE"},
		{0, "", "disconnect", "HTTP_TRANSPORT_ERROR"},
		{200, "x", "overflow", "RESPONSE_TOO_LARGE"},
	} {
		responseMu.Lock()
		status, body, action = tt.status, tt.body, tt.action
		responseMu.Unlock()
		before := calls.Load()
		result := call(t, ctx, session, "journal_list", map[string]any{"host": "qa"})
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
	action = ""
	status = 200
	body = `{"future":9007199254740993,"requests":[{"future":true}]}`
	result := call(t, ctx, session, "journal_list", map[string]any{"host": "qa"})
	e := scenarioEnvelope(t, result)
	if e.Outcome != "success" || !sameFilesJSON(t, e.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("Go subject validation or precision loss: %+v", e)
	}
	if err := schema.Validate(result.StructuredContent); err == nil {
		t.Fatal("strict journal summary schema relaxed")
	}
	status = 500
	body = `{"error":{"code":"INTERNAL_ERROR","message":"failed"},"precise":9007199254740993}`
	result = call(t, ctx, session, "journal_list", map[string]any{"host": "qa"})
	e = scenarioEnvelope(t, result)
	if e.Outcome != "error" || !sameFilesJSON(t, e.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("raw error/precision changed: %+v", e)
	}
}

func TestJournalListCancellationOutcome(t *testing.T) {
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
			response, adapterError := client.ListJournal(ctx, endpoint.URL, api.JournalListOptions{})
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
