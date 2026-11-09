package remotetools

import (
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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const scenarioState = `{"scenarios":["demo"],"activeScenario":null,"installedMappings":[],"cleanupRequired":true}`

func scenarioSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB) {
	t.Helper()
	client := api.NewClient()
	t.Cleanup(client.Close)
	return toolSession(t, func(server *mcp.Server, db *sql.DB) {
		RegisterScenarios(server, db, client)
	})
}

func scenarioEnvelope(t *testing.T, result *mcp.CallToolResult) apiEnvelope {
	t.Helper()
	if result.StructuredContent == nil || len(result.Content) != 1 {
		t.Fatalf("missing structured/text envelope: %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("unexpected content: %T", result.Content[0])
	}
	var envelope apiEnvelope
	if err := json.Unmarshal([]byte(text.Text), &envelope); err != nil {
		t.Fatal(err)
	}
	var structured, fallback any
	encoded, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &structured); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(text.Text), &fallback); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(structured, fallback) {
		t.Fatalf("structured/text outputs differ: %s", text.Text)
	}
	if result.IsError != (envelope.Outcome != "success" || envelope.AdapterError != nil) {
		t.Fatalf("wrong isError flag: %+v", result)
	}
	return envelope
}

func TestScenarioSchemaAndLocalErrors(t *testing.T) {
	ctx, session, db := scenarioSession(t)
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "scenarios_list" {
		t.Fatalf("unexpected HTTP tools: %+v", tools)
	}
	tool := tools.Tools[0]
	schema := tool.InputSchema.(map[string]any)
	properties := schema["properties"].(map[string]any)
	host := properties["host"].(map[string]any)
	if schema["additionalProperties"] != false || len(properties) != 1 || host["type"] != "string" || host["minLength"] != float64(1) {
		t.Fatalf("unexpected input schema: %+v", schema)
	}
	if tool.OutputSchema == nil || tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
		t.Fatalf("missing output contract/read-only hint: %+v", tool)
	}
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, scenarioState)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, db, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		args map[string]any
		code string
	}{
		{nil, "NO_CURRENT_HOST"},
		{map[string]any{"host": "missing"}, "HOST_NOT_FOUND"},
		{map[string]any{"host": ""}, "INVALID_ARGUMENT"},
		{map[string]any{"host": " "}, "INVALID_ARGUMENT"},
		{map[string]any{"host": nil}, "INVALID_ARGUMENT"},
		{map[string]any{"host": 1}, "INVALID_ARGUMENT"},
		{map[string]any{"host": "qa", "path": "unexpected"}, "INVALID_ARGUMENT"},
	} {
		result := call(t, ctx, session, "scenarios_list", tt.args)
		envelope := scenarioEnvelope(t, result)
		if !result.IsError || envelope.Host != nil || envelope.HTTPStatus != nil || string(envelope.Data) != "null" ||
			envelope.AdapterError == nil || envelope.AdapterError.Code != tt.code {
			t.Fatalf("%v -> %+v; want %s", tt.args, envelope, tt.code)
		}
	}
	for _, raw := range []json.RawMessage{json.RawMessage("[]"), json.RawMessage("null")} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "scenarios_list", Arguments: raw})
		if err != nil {
			t.Fatal(err)
		}
		if envelope := scenarioEnvelope(t, result); envelope.AdapterError == nil || envelope.AdapterError.Code != "INVALID_ARGUMENT" {
			t.Fatalf("invalid argument root accepted: %+v", envelope)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("local errors caused %d HTTP calls", calls.Load())
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	envelope := scenarioEnvelope(t, call(t, ctx, session, "scenarios_list", map[string]any{"host": "qa"}))
	if envelope.AdapterError == nil || envelope.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 {
		t.Fatalf("SQLite failure was lost or caused HTTP: %+v", envelope)
	}
}

func TestScenarioHostSnapshotAndSQLiteIsFree(t *testing.T) {
	ctx, session, db := scenarioSession(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var released atomic.Bool
	defer func() {
		if !released.Swap(true) {
			close(release)
		}
	}()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/__admin/zeta/api/scenarios" {
			t.Errorf("first path = %s", r.URL.Path)
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		fmt.Fprint(w, scenarioState)
	}))
	t.Cleanup(first.Close)
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/__zeta/api/scenarios" {
			t.Errorf("second path = %s", r.URL.Path)
		}
		fmt.Fprint(w, scenarioState)
	}))
	t.Cleanup(second.Close)
	for alias, url := range map[string]string{"first": first.URL + "/__admin/zeta/api", "second": second.URL + "/__zeta/api/"} {
		if _, err := addFixtureHost(ctx, db, alias, url); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: new("first")}); err != nil {
		t.Fatal(err)
	}
	results := make(chan *mcp.CallToolResult, 1)
	failures := make(chan error, 1)
	go func() {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "scenarios_list"})
		if err != nil {
			failures <- err
		} else {
			results <- result
		}
	}()
	select {
	case <-entered:
	case err := <-failures:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal("HTTP request did not start")
	}
	updateCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := localdb.UpdateSettings(updateCtx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: new("second")}); err != nil {
		t.Fatalf("SQLite was held across HTTP: %v", err)
	}
	released.Store(true)
	close(release)
	var result *mcp.CallToolResult
	select {
	case result = <-results:
	case err := <-failures:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	envelope := scenarioEnvelope(t, result)
	if envelope.Host == nil || *envelope.Host != "first" || envelope.Outcome != "success" {
		t.Fatalf("in-flight request was redirected by global selection: %+v", envelope)
	}
	for _, args := range []map[string]any{nil, {"host": "first"}} {
		envelope = scenarioEnvelope(t, call(t, ctx, session, "scenarios_list", args))
		want := "second"
		if args != nil {
			want = "first"
		}
		if envelope.Host == nil || *envelope.Host != want || envelope.HTTPStatus == nil || *envelope.HTTPStatus != 200 || string(envelope.Data) != scenarioState {
			t.Fatalf("unexpected HTTP envelope: %+v", envelope)
		}
	}
	settings, err := localdb.GetSettings(ctx, db)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "second" {
		t.Fatalf("explicit host changed settings: %+v, %v", settings, err)
	}
}

func TestScenarioHTTPErrorEnvelopes(t *testing.T) {
	for _, tt := range []struct {
		status     int
		body, code string
	}{
		{400, `{"error":{"code":"INVALID_REQUEST","message":"bad"}}`, ""},
		{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"denied"}}`, ""},
		{404, `{"error":{"code":"NOT_FOUND","message":"missing"}}`, ""},
		{500, `{"error":{"code":"IO_ERROR","message":"failed"},"state":{"activeScenario":null},"saved":false,"precise":9007199254740993}`, ""},
		{202, scenarioState, "UNEXPECTED_HTTP_STATUS"},
		{200, "{", "INVALID_HTTP_RESPONSE"},
	} {
		t.Run(fmt.Sprint(tt.status)+tt.code, func(t *testing.T) {
			ctx, session, db := scenarioSession(t)
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer endpoint.Close()
			if _, err := addFixtureHost(ctx, db, "qa", endpoint.URL+"/__zeta/api"); err != nil {
				t.Fatal(err)
			}
			result := call(t, ctx, session, "scenarios_list", map[string]any{"host": "qa"})
			envelope := scenarioEnvelope(t, result)
			if !result.IsError || envelope.Host == nil || *envelope.Host != "qa" || envelope.HTTPStatus == nil || *envelope.HTTPStatus != tt.status || envelope.Outcome != "error" {
				t.Fatalf("lost HTTP error context: %+v", envelope)
			}
			if tt.body != "{" && string(envelope.Data) != tt.body {
				t.Fatalf("API JSON was changed: %s", envelope.Data)
			}
			if tt.code == "" && envelope.AdapterError != nil {
				t.Fatalf("API error was replaced by adapter error: %+v", envelope)
			}
			if tt.code != "" && (envelope.AdapterError == nil || envelope.AdapterError.Code != tt.code) {
				t.Fatalf("wrong adapter error: %+v", envelope)
			}
		})
	}
}

func TestScenarioMCPBodyLimit(t *testing.T) {
	ctx, session, db := scenarioSession(t)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(api.MaxBodyBytes+1))
		fmt.Fprint(w, strings.Repeat("x", 1024))
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, db, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	envelope := scenarioEnvelope(t, call(t, ctx, session, "scenarios_list", map[string]any{"host": "qa"}))
	if envelope.AdapterError == nil || envelope.AdapterError.Code != "RESPONSE_TOO_LARGE" || string(envelope.Data) != "null" {
		t.Fatalf("body limit lost envelope: %+v", envelope)
	}
}
