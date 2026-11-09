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

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/localdb"
	"zeta-assistant/internal/localtools"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func fileReadSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB) {
	t.Helper()
	client := api.NewClient()
	t.Cleanup(client.Close)
	return toolSession(t, func(server *mcp.Server, db *sql.DB) {
		localtools.RegisterPing(server)
		localtools.RegisterHosts(server, db)
		localtools.RegisterSettings(server, db)
		RegisterScenarios(server, db, client)
		RegisterScenarioFilesTree(server, db, client)
		RegisterResponseFilesTree(server, db, client)
		RegisterFileRead(server, db, client)
	})
}

func TestFileReadPublishedSchemas(t *testing.T) {
	ctx, session, _ := fileReadSession(t)
	response, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"ping": true, "host_add": true, "hosts_list": true,
		"host_rename": true, "host_set_project": true, "settings_get": true, "settings_update": true,
		"scenarios_list": true, "scenario_files_tree": true,
		"response_files_tree": true, "file_read": true,
	}
	if len(response.Tools) != len(want) {
		t.Fatalf("unexpected tools: %+v", response.Tools)
	}
	for _, tool := range response.Tools {
		if !want[tool.Name] {
			t.Fatalf("unexpected tool: %s", tool.Name)
		}
		delete(want, tool.Name)
		if tool.Name != "file_read" {
			continue
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Fatal("missing read-only annotation")
		}
		for side, value := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
			var expected any
			if err := json.Unmarshal(mustLoadSchema("file_read."+side+".json"), &expected); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(value, expected) {
				t.Fatalf("published %s schema differs", side)
			}
			resolveToolSchema(t, value)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing tools: %v", want)
	}
	if result := call(t, ctx, session, "ping", nil); result.IsError {
		t.Fatalf("ping regressed: %+v", result)
	}
}

func TestFileReadInputSchemaWorkspacePaths(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("file_read.input.json"))
	for _, area := range []string{"scenarios", "responses"} {
		for _, path := range []string{
			"demo/mappings/a.json", "имя с пробелами/ответ.txt", "a%2Fb/%/+&?#.txt",
			".", "./file", "a//./b/", "...", "a/..x", "a/.hidden", " ", " a ", "a/C:file",
			// Сохраняем точную семантику OpenAPI: точка в ECMA не пересекает эти разделители строк.
			"a\u2028/../file", "a\u2029/../file",
		} {
			if err := schema.Validate(map[string]any{"area": area, "path": path}); err != nil {
				t.Errorf("WorkspacePath %q rejected (do not apply ObjectPath): %v", path, err)
			}
		}
		for _, path := range []string{"", "/absolute", "C:file", "z:/file", "\\file", "a\\b", "..", "../file", "a/../b", "a/.."} {
			if err := schema.Validate(map[string]any{"area": area, "path": path}); err == nil {
				t.Errorf("invalid path %q accepted", path)
			}
		}
		for r := rune(0); r <= 0x9f; r++ {
			if r > 0x1f && r < 0x7f {
				continue
			}
			if err := schema.Validate(map[string]any{"area": area, "path": "a" + string(r) + "b"}); err == nil {
				t.Errorf("ISO control U+%04X accepted", r)
			}
		}
	}
	for _, raw := range []string{
		`{}`, `{"area":"scenarios"}`, `{"path":"a"}`,
		`{"area":"other","path":"a"}`, `{"area":null,"path":"a"}`,
		`{"area":"scenarios","path":null}`, `{"area":"scenarios","path":1}`,
		`{"area":"responses","path":"a","host":null}`, `{"area":"responses","path":"a","host":""}`,
		`{"area":"responses","path":"a","scope":"x"}`, `[]`, `null`,
	} {
		if err := validateSchemaJSON(t, schema, raw); err == nil {
			t.Errorf("invalid input accepted: %s", raw)
		}
	}
}

func TestFileReadOutputSchema(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("file_read.output.json"))
	for _, content := range []string{"", "\ufefftext\r\nnext\n\t", `{"request":{"url":"/a"}}`} {
		raw, err := json.Marshal(map[string]string{"content": content})
		if err != nil {
			t.Fatal(err)
		}
		if err := validateSchemaJSON(t, schema, schemaSuccess(string(raw))); err != nil {
			t.Errorf("valid content rejected: %v", err)
		}
	}
	for _, data := range []string{`{}`, `null`, `{"content":null}`, `{"content":1}`, `{"content":{}}`, `{"content":"","extra":true}`} {
		if err := validateSchemaJSON(t, schema, schemaSuccess(data)); err == nil {
			t.Errorf("invalid success accepted: %s", data)
		}
	}
	for r := rune(0); r <= 0x9f; r++ {
		if r > 0x1f && r < 0x7f {
			continue
		}
		raw, err := json.Marshal(map[string]string{"content": "a" + string(r) + "b"})
		if err != nil {
			t.Fatal(err)
		}
		err = validateSchemaJSON(t, schema, schemaSuccess(string(raw)))
		allowed := r == '\t' || r == '\r' || r == '\n'
		if (err == nil) != allowed {
			t.Errorf("content control U+%04X allowed=%v: %v", r, allowed, err)
		}
	}
	for _, raw := range []string{
		`{"host":null,"httpStatus":null,"outcome":"error","data":null,"adapterError":{"code":"INVALID_ARGUMENT","message":"bad"}}`,
		`{"host":"qa","httpStatus":413,"outcome":"error","data":{"error":{"code":"FILE_TOO_LARGE","message":"large"},"future":false}}`,
		`{"host":"qa","httpStatus":null,"outcome":"unknown","data":null}`,
	} {
		if err := validateSchemaJSON(t, schema, raw); err != nil {
			t.Errorf("existing error envelope rejected: %v", err)
		}
	}
}

func TestFileReadMCPLocalErrors(t *testing.T) {
	ctx, session, db := fileReadSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"content":""}`)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, db, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, arguments := range []json.RawMessage{
		nil, json.RawMessage(`{}`), json.RawMessage(`[]`), json.RawMessage(`null`),
		json.RawMessage(`{"area":"bad","path":"a","host":"qa"}`),
		json.RawMessage(`{"area":"scenarios","path":"","host":"qa"}`),
		json.RawMessage(`{"area":"scenarios","path":"a","host":null}`),
		json.RawMessage(`{"area":"scenarios","path":"a","host":1}`),
		json.RawMessage(`{"area":"scenarios","path":"a","host":" "}`),
		json.RawMessage(`{"area":"scenarios","path":"../a","host":"qa"}`),
		json.RawMessage(`{"area":"scenarios","path":"C:a","host":"qa"}`),
		json.RawMessage(`{"area":"responses","path":"a","scope":"x","host":"qa"}`),
		json.RawMessage(`{"area":"responses","path":"a","headers":{},"host":"qa"}`),
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "file_read", Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		envelope := scenarioEnvelope(t, result)
		if envelope.AdapterError == nil || envelope.AdapterError.Code != "INVALID_ARGUMENT" || envelope.Host != nil || envelope.HTTPStatus != nil || string(envelope.Data) != "null" {
			t.Fatalf("invalid arguments lost context: %s / %+v", arguments, envelope)
		}
	}
	for _, tt := range []struct{ host, code string }{{"", "NO_CURRENT_HOST"}, {"missing", "HOST_NOT_FOUND"}} {
		args := map[string]any{"area": "scenarios", "path": "file"}
		if tt.host != "" {
			args["host"] = tt.host
		}
		envelope := scenarioEnvelope(t, call(t, ctx, session, "file_read", args))
		if envelope.AdapterError == nil || envelope.AdapterError.Code != tt.code || envelope.Host != nil || envelope.HTTPStatus != nil {
			t.Fatalf("host failure: %+v", envelope)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	envelope := scenarioEnvelope(t, call(t, ctx, session, "file_read", map[string]any{"area": "responses", "path": "file", "host": "qa"}))
	if envelope.AdapterError == nil || envelope.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 {
		t.Fatalf("local failures dispatched HTTP: %+v, calls=%d", envelope, calls.Load())
	}
}

func TestFileReadMCPBothAreasAndHosts(t *testing.T) {
	ctx, session, db := fileReadSession(t)
	var calls atomic.Int64
	path := "директория//./a%2F +&#%.json"
	contents := []string{"", "\ufefffirst\r\nsecond\n\t", `{"request":{"method":"GET"},"response":{"body":"ok"}}`}
	var body string
	var wantArea, wantPrefix string
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != wantPrefix+"/files/"+wantArea+"/content" || len(r.URL.Query()) != 1 || len(r.URL.Query()["path"]) != 1 || r.URL.Query().Get("path") != path {
			t.Errorf("request changed: %s", r.URL)
		}
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	for alias, prefix := range map[string]string{"admin": "/__admin/zeta/api", "public": "/__zeta/api"} {
		if _, err := addFixtureHost(ctx, db, alias, endpoint.URL+prefix); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: new("admin")}); err != nil {
		t.Fatal(err)
	}
	output := resolveToolSchema(t, mustLoadSchema("file_read.output.json"))
	for _, area := range []string{"scenarios", "responses"} {
		wantArea = area
		for _, alias := range []string{"admin", "public"} {
			wantPrefix = "/__admin/zeta/api"
			args := map[string]any{"area": area, "path": path}
			if alias == "public" {
				args["host"] = alias
				wantPrefix = "/__zeta/api"
			}
			for _, content := range contents {
				raw, err := json.Marshal(map[string]string{"content": content})
				if err != nil {
					t.Fatal(err)
				}
				body = string(raw)
				before := calls.Load()
				result := call(t, ctx, session, "file_read", args)
				envelope := scenarioEnvelope(t, result)
				if result.IsError || envelope.Outcome != "success" || envelope.AdapterError != nil || envelope.Host == nil || *envelope.Host != alias ||
					envelope.HTTPStatus == nil || *envelope.HTTPStatus != 200 || !sameFilesJSON(t, envelope.Data, body) || calls.Load() != before+1 {
					t.Fatalf("read changed: %+v, calls=%d", envelope, calls.Load())
				}
				if err := output.Validate(result.StructuredContent); err != nil {
					t.Fatalf("actual result violates schema: %v", err)
				}
			}
		}
	}
	settings, err := localdb.GetSettings(ctx, db)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "admin" {
		t.Fatalf("explicit host changed settings: %+v, %v", settings, err)
	}
}

func TestFileReadMCPResponsesAndSchemaSeparation(t *testing.T) {
	ctx, session, db := fileReadSession(t)
	var status int
	var body string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, db, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	output := resolveToolSchema(t, mustLoadSchema("file_read.output.json"))
	for _, area := range []string{"scenarios", "responses"} {
		for _, tt := range []struct {
			status     int
			body, code string
		}{
			{400, `{"error":{"code":"INVALID_PATH","message":"bad"}}`, ""},
			{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, ""},
			{404, `{"error":{"code":"NOT_FOUND","message":"missing"}}`, ""},
			{413, `{"error":{"code":"FILE_TOO_LARGE","message":"large"}}`, ""},
			{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"binary"}}`, ""},
			{500, `{"error":{"code":"IO_ERROR","message":"failure"},"state":{"activeScenario":null},"saved":false,"precise":9007199254740993}`, ""},
			{200, "{", "INVALID_HTTP_RESPONSE"},
			{202, `{"content":"pending"}`, "UNEXPECTED_HTTP_STATUS"},
			{200, `{"content":null,"future":9007199254740993}`, ""},
		} {
			status, body = tt.status, tt.body
			before := calls.Load()
			result := call(t, ctx, session, "file_read", map[string]any{"area": area, "path": "file", "host": "qa"})
			envelope := scenarioEnvelope(t, result)
			if result.IsError != (tt.status != 200 || tt.code != "") || envelope.HTTPStatus == nil || *envelope.HTTPStatus != status ||
				envelope.Host == nil || *envelope.Host != "qa" || calls.Load() != before+1 {
				t.Fatalf("response context changed: %+v", envelope)
			}
			if body != "{" && !sameFilesJSON(t, envelope.Data, body) {
				t.Fatalf("raw body changed: %s", envelope.Data)
			}
			if tt.code == "" && envelope.AdapterError != nil || tt.code != "" && (envelope.AdapterError == nil || envelope.AdapterError.Code != tt.code) {
				t.Fatalf("adapter result changed: %+v", envelope)
			}
			err := output.Validate(result.StructuredContent)
			// HTTP-клиент и SDK пропускают любой JSON-объект; строгой остаётся только схема.
			if status == 200 && tt.code == "" {
				if err == nil {
					t.Fatal("outputSchema was relaxed to accept invalid/extra content")
				}
			} else if err != nil {
				t.Fatalf("error envelope violates schema: %v", err)
			}
			if strings.Contains(body, "9007199254740993") {
				text := result.Content[0].(*mcp.TextContent).Text
				if !strings.Contains(text, "9007199254740993") {
					t.Fatal("fallback lost number precision")
				}
			}
		}
	}
}

func TestFileReadMCPBodyLimit(t *testing.T) {
	ctx, session, db := fileReadSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Length", fmt.Sprint(api.MaxBodyBytes+1))
		fmt.Fprint(w, "x")
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, db, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, area := range []string{"scenarios", "responses"} {
		before := calls.Load()
		result := call(t, ctx, session, "file_read", map[string]any{"area": area, "path": "file", "host": "qa"})
		envelope := scenarioEnvelope(t, result)
		if envelope.AdapterError == nil || envelope.AdapterError.Code != "RESPONSE_TOO_LARGE" ||
			envelope.Host == nil || *envelope.Host != "qa" || envelope.HTTPStatus == nil || *envelope.HTTPStatus != 200 ||
			string(envelope.Data) != "null" || calls.Load() != before+1 {
			t.Fatalf("body limit lost context or retried: %+v", envelope)
		}
	}
}

func TestFileReadPreservesOpenAPIUnicodePathEdgeCase(t *testing.T) {
	ctx, session, db := fileReadSession(t)
	var calls atomic.Int64
	path := "a\u2028/../file"
	body := `{"error":{"code":"INVALID_PATH","message":"Server rejected the path"}}`
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("path") != path {
			t.Errorf("path changed: %s", r.URL)
		}
		w.WriteHeader(400)
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, db, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	envelope := scenarioEnvelope(t, call(t, ctx, session, "file_read", map[string]any{"area": "scenarios", "path": path, "host": "qa"}))
	if calls.Load() != 1 || envelope.AdapterError != nil || envelope.HTTPStatus == nil || *envelope.HTTPStatus != 400 || !sameFilesJSON(t, envelope.Data, body) {
		t.Fatalf("server path validation was changed or lost: %+v, calls=%d", envelope, calls.Load())
	}
}
