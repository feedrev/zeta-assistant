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

func scenarioWriteSession(t *testing.T) (context.Context, *mcp.ClientSession, *config.Store) {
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
	})
}

func TestScenarioFileWritePublishedSchemas(t *testing.T) {
	ctx, session, _ := scenarioWriteSession(t)
	response, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Tools) != 13 {
		t.Fatalf("expected existing tools and scenario write: %+v", response.Tools)
	}
	found := false
	for _, tool := range response.Tools {
		if tool.Name == "file_write" {
			t.Fatalf("unexpected write tool: %s", tool.Name)
		}
		if tool.Name != "scenario_file_write" {
			continue
		}
		found = true
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint || tool.Annotations.IdempotentHint {
			t.Fatalf("mutation annotations missing: %+v", tool.Annotations)
		}
		for side, value := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
			var expected any
			if err := json.Unmarshal(mustLoadSchema("scenario_file_write."+side+".json"), &expected); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(value, expected) {
				t.Fatalf("published %s schema differs", side)
			}
			resolveToolSchema(t, value)
		}
	}
	if !found {
		t.Fatal("scenario write is not registered")
	}
	// Повторно используем согласованные правила пути, а не ObjectPath.
	var read, write struct {
		Defs map[string]json.RawMessage `json:"$defs"`
	}
	if err := json.Unmarshal(mustLoadSchema("file_read.input.json"), &read); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(mustLoadSchema("scenario_file_write.input.json"), &write); err != nil {
		t.Fatal(err)
	}
	if !sameFilesJSON(t, write.Defs["WorkspacePath"], string(read.Defs["WorkspacePath"])) {
		t.Fatal("WorkspacePath changed")
	}
}

func TestScenarioFileWriteSchemaValidation(t *testing.T) {
	input := resolveToolSchema(t, mustLoadSchema("scenario_file_write.input.json"))
	output := resolveToolSchema(t, mustLoadSchema("scenario_file_write.output.json"))
	for _, path := range []string{".", "a//./b/", "...", " ", "сценарии/a%2F + & #.txt", "a\u2028/../b"} {
		for _, content := range []string{"", "\ufeffline\r\nnext\n\t", `{"request":{"url":"/a"}}`} {
			if err := input.Validate(map[string]any{"path": path, "content": content}); err != nil {
				t.Errorf("valid text/path rejected: %v", err)
			}
		}
	}
	for r := rune(0); r <= 0x9f; r++ {
		if r > 0x1f && r < 0x7f {
			continue
		}
		err := input.Validate(map[string]any{"path": "file", "content": "a" + string(r) + "b"})
		allowed := r == '\t' || r == '\r' || r == '\n'
		if (err == nil) != allowed {
			t.Errorf("content control U+%04X allowed=%v: %v", r, allowed, err)
		}
		if err := input.Validate(map[string]any{"path": "a" + string(r) + "b", "content": ""}); err == nil {
			t.Errorf("path control U+%04X accepted", r)
		}
	}
	for _, raw := range []string{
		`{}`, `{"path":"file"}`, `{"content":""}`, `{"path":null,"content":""}`,
		`{"path":"file","content":null}`, `{"path":"file","content":{}}`,
		`{"path":"","content":""}`, `{"path":"../file","content":""}`,
		`{"path":"C:file","content":""}`, `{"path":"file","content":"","host":null}`,
		`{"path":"file","content":"","area":"responses"}`,
	} {
		if err := validateSchemaJSON(t, input, raw); err == nil {
			t.Errorf("invalid input accepted: %s", raw)
		}
	}
	for _, tt := range []struct {
		data  string
		valid bool
	}{
		{`{"saved":true,"mappingUpdated":false}`, true},
		{`{"saved":true,"mappingUpdated":true}`, true},
		{`{"saved":false,"mappingUpdated":false}`, false},
		{`{"saved":true}`, false},
		{`{"saved":null,"mappingUpdated":false}`, false},
		{`{"saved":true,"mappingUpdated":false,"future":true}`, false},
		{`null`, false},
	} {
		if err := validateSchemaJSON(t, output, schemaSuccess(tt.data)); (err == nil) != tt.valid {
			t.Errorf("data=%s valid=%v: %v", tt.data, tt.valid, err)
		}
	}
	for _, raw := range []string{
		`{"host":null,"httpStatus":null,"outcome":"error","data":null,"adapterError":{"code":"INVALID_ARGUMENT","message":"bad"}}`,
		`{"host":"qa","httpStatus":500,"outcome":"error","data":{"saved":true,"path":"demo/mappings/a.json","error":{"code":"IO_ERROR","message":"bad"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true}}}`,
		`{"host":"qa","httpStatus":200,"outcome":"unknown","data":null,"adapterError":{"code":"HTTP_TIMEOUT","message":"lost"}}`,
	} {
		if err := validateSchemaJSON(t, output, raw); err != nil {
			t.Errorf("existing envelope rejected: %v", err)
		}
	}
}

func TestScenarioFileWriteLocalErrorsBeforeHTTP(t *testing.T) {
	ctx, session, store := scenarioWriteSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{}`, `[]`, `null`, `{"path":"file"}`, `{"content":"text"}`,
		`{"path":"file","content":null,"host":"qa"}`,
		`{"path":"file","content":7,"host":"qa"}`,
		`{"path":"file","content":"","host":null}`,
		`{"path":"file","content":"","host":" "}`,
		`{"path":"../file","content":"","host":"missing"}`,
		`{"path":"file","content":"","area":"responses","host":"qa"}`,
		`{"path":"file","content":"","headers":{},"host":"qa"}`,
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "scenario_file_write", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		envelope := scenarioEnvelope(t, result)
		if envelope.Outcome != "error" || envelope.AdapterError == nil || envelope.AdapterError.Code != "INVALID_ARGUMENT" || envelope.Host != nil || envelope.HTTPStatus != nil {
			t.Fatalf("local argument failure lost: %s / %+v", raw, envelope)
		}
	}
	for _, tt := range []struct{ host, code string }{{"", "NO_CURRENT_HOST"}, {"missing", "HOST_NOT_FOUND"}} {
		args := map[string]any{"path": "file", "content": ""}
		if tt.host != "" {
			args["host"] = tt.host
		}
		envelope := scenarioEnvelope(t, call(t, ctx, session, "scenario_file_write", args))
		if envelope.Outcome != "error" || envelope.AdapterError == nil || envelope.AdapterError.Code != tt.code || envelope.Host != nil || envelope.HTTPStatus != nil {
			t.Fatalf("host failure: %+v", envelope)
		}
	}
	breakConfig(t)
	envelope := scenarioEnvelope(t, call(t, ctx, session, "scenario_file_write", map[string]any{"path": "file", "content": "", "host": "qa"}))
	if envelope.AdapterError == nil || envelope.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 {
		t.Fatalf("local failure dispatched HTTP: %+v, calls=%d", envelope, calls.Load())
	}
}

func TestScenarioFileWriteMCPHostsAndContent(t *testing.T) {
	ctx, session, store := scenarioWriteSession(t)
	var calls atomic.Int64
	path := "сценарии//./a%2F % + & #.json"
	var prefix, content string
	var mappingUpdated bool
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "PUT" || r.URL.Path != prefix+"/files/scenarios/content" || r.URL.RawQuery != "" {
			t.Errorf("unexpected operation: %s %s", r.Method, r.URL)
		}
		if h := r.Header.Values("X-Zeta-Request"); len(h) != 1 || h[0] != "1" {
			t.Errorf("marker: %v", h)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || body["path"] != path || body["content"] != content {
			t.Errorf("body changed: %+v, %v", body, err)
		}
		fmt.Fprintf(w, `{"saved":true,"mappingUpdated":%t}`, mappingUpdated)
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
	schema := resolveToolSchema(t, mustLoadSchema("scenario_file_write.output.json"))
	for _, alias := range []string{"admin", "public"} {
		mappingUpdated = alias == "admin"
		prefix = "/__admin/zeta/api"
		if alias == "public" {
			prefix = "/__zeta/api"
		}
		for _, text := range []string{"", "\ufeffстрока\r\nnext\n\t% + & #", `{"request":{"url":"/a"}}`} {
			content = text
			args := map[string]any{"path": path, "content": content}
			if alias == "public" {
				args["host"] = alias
			}
			before := calls.Load()
			result := call(t, ctx, session, "scenario_file_write", args)
			envelope := scenarioEnvelope(t, result)
			if result.IsError || envelope.Outcome != "success" || envelope.AdapterError != nil || envelope.Host == nil || *envelope.Host != alias || envelope.HTTPStatus == nil || *envelope.HTTPStatus != 200 ||
				!sameFilesJSON(t, envelope.Data, fmt.Sprintf(`{"saved":true,"mappingUpdated":%t}`, mappingUpdated)) || calls.Load() != before+1 {
				t.Fatalf("write changed/repeated: %+v", envelope)
			}
			if err := schema.Validate(result.StructuredContent); err != nil {
				t.Fatal(err)
			}
		}
	}
	settings, err := store.GetSettings(ctx)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "admin" {
		t.Fatalf("explicit write switched current host: %+v, %v", settings, err)
	}
}

func TestScenarioFileWriteMCPHTTPResults(t *testing.T) {
	ctx, session, store := scenarioWriteSession(t)
	var responseMu sync.Mutex
	var status int
	var body string
	var disconnect, oversized bool
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responseMu.Lock()
		status, body, disconnect, oversized := status, body, disconnect, oversized
		responseMu.Unlock()
		calls.Add(1)
		if r.Method != "PUT" {
			t.Errorf("hidden operation: %s", r.Method)
		}
		io.Copy(io.Discard, r.Body)
		if disconnect {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		if oversized {
			w.Header().Set("Content-Length", fmt.Sprint(api.MaxBodyBytes+1))
			w.WriteHeader(200)
			fmt.Fprint(w, "x")
			return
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
	schema := resolveToolSchema(t, mustLoadSchema("scenario_file_write.output.json"))
	for _, tt := range []struct {
		status                int
		body, code, outcome   string
		disconnect, oversized bool
	}{
		{200, `{"saved":true,"mappingUpdated":false}`, "", "success", false, false},
		{200, `{"saved":true,"mappingUpdated":true,"precise":9007199254740993}`, "", "success", false, false},
		{400, `{"error":{"code":"INVALID_PATH","message":"bad"}}`, "", "error", false, false},
		{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, "", "error", false, false},
		{404, `{"error":{"code":"NOT_FOUND","message":"missing"}}`, "", "error", false, false},
		{413, `{"error":{"code":"FILE_TOO_LARGE","message":"large"}}`, "", "error", false, false},
		{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"binary"}}`, "", "error", false, false},
		{500, `{"saved":true,"path":"demo/mappings/a.json","error":{"code":"MAPPING_APPLY_FAILED","message":"apply/cleanup failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true}}`, "", "error", false, false},
		{409, `{"saved":false,"path":"demo/mappings/a.json","error":{"code":"MAPPING_ID_CHANGE","message":"changed"},"state":{"activeScenario":"demo","installedMappings":[],"cleanupRequired":false}}`, "", "error", false, false},
		{422, `{"error":{"code":"INVALID_MAPPING","message":"bad"}}`, "", "error", false, false},
		{307, `{"future":null}`, "UNEXPECTED_HTTP_STATUS", "unknown", false, false},
		{200, "{", "INVALID_HTTP_RESPONSE", "unknown", false, false},
		{500, `{"future":null}`, "INVALID_HTTP_RESPONSE", "unknown", false, false},
		{0, "", "HTTP_TRANSPORT_ERROR", "unknown", true, false},
		{200, "", "RESPONSE_TOO_LARGE", "unknown", false, true},
	} {
		responseMu.Lock()
		status, body, disconnect, oversized = tt.status, tt.body, tt.disconnect, tt.oversized
		responseMu.Unlock()
		before := calls.Load()
		result := call(t, ctx, session, "scenario_file_write", map[string]any{"path": "file", "content": "text", "host": "qa"})
		envelope := scenarioEnvelope(t, result)
		if envelope.Outcome != tt.outcome || result.IsError != (tt.outcome != "success") || envelope.Host == nil || *envelope.Host != "qa" || calls.Load() != before+1 {
			t.Fatalf("write outcome/retry: %+v", envelope)
		}
		if tt.status == 0 && envelope.HTTPStatus != nil || tt.status != 0 && (envelope.HTTPStatus == nil || *envelope.HTTPStatus != tt.status) {
			t.Fatalf("known status lost: %+v", envelope)
		}
		if tt.code == "" && envelope.AdapterError != nil || tt.code != "" && (envelope.AdapterError == nil || envelope.AdapterError.Code != tt.code) {
			t.Fatalf("adapter error: %+v", envelope)
		}
		if strings.HasPrefix(body, "{") && body != "{" && !sameFilesJSON(t, envelope.Data, body) {
			t.Fatalf("raw body changed: %s", envelope.Data)
		}
		schemaErr := schema.Validate(result.StructuredContent)
		if tt.status == 200 && strings.Contains(body, `"mappingUpdated":true`) {
			if schemaErr == nil {
				t.Fatal("strict output schema accepted extra success fields")
			}
		} else if schemaErr != nil {
			t.Fatalf("actual result violates envelope schema: %v", schemaErr)
		}
		if strings.Contains(body, "9007199254740993") && !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
			t.Fatal("fallback lost integer precision")
		}
	}
}

func TestScenarioMutationEnvelopeCancellationAndTimeout(t *testing.T) {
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
			response, adapterError := client.WriteScenarioFile(ctx, endpoint.URL, "file", "text")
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
				t.Fatalf("cancellation outcome: %+v, calls=%d", envelope, calls.Load())
			}
		})
	}
}

func scenarioWriteErrorData(code string, saved *bool) string {
	if saved == nil {
		return `{"error":{"code":"` + code + `","message":"failed"}}`
	}
	return fmt.Sprintf(`{"saved":%t,"path":"demo/mappings/a.json","error":{"code":%q,"message":"failed"},"state":{"activeScenario":null,"installedMappings":[{"id":"11111111-1111-4111-8111-111111111111","sourcePath":"demo/mappings/a.json"}],"cleanupRequired":true}}`, *saved, code)
}

func TestScenarioFileWriteOrdinaryAndPartialErrors(t *testing.T) {
	ctx, session, store := scenarioWriteSession(t)
	var status int
	var body string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "PUT" || r.URL.Path != "/__zeta/api/files/scenarios/content" {
			t.Errorf("hidden operation: %s %s", r.Method, r.URL)
		}
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	schema := resolveToolSchema(t, mustLoadSchema("scenario_file_write.output.json"))
	for _, tt := range []struct {
		status  int
		code    string
		partial bool
	}{
		{400, "INVALID_REQUEST", false},
		{400, "INVALID_PATH", false},
		{400, "INVALID_PATH", true},
		{400, "NOT_DIRECTORY", true},
		{400, "NOT_FILE", true},
		{403, "FORBIDDEN_PATH", false},
		{403, "ACCESS_DENIED", false},
		{403, "FORBIDDEN_PATH", true},
		{403, "ACCESS_DENIED", true},
		{404, "NOT_FOUND", false},
		{404, "NOT_FOUND", true},
		{409, "MAPPING_ID_CHANGE", true},
		{409, "MAPPING_ID_CONFLICT", true},
		{413, "FILE_TOO_LARGE", false},
		{415, "UNSUPPORTED_TEXT", false},
		{422, "INVALID_MAPPING", false},
		{422, "INVALID_MAPPING", true},
		{500, "IO_ERROR", false},
		{500, "INTERNAL_ERROR", false},
		{500, "IO_ERROR", true},
		{500, "MAPPING_APPLY_FAILED", true},
	} {
		variants := []*bool{nil}
		if tt.partial {
			variants = []*bool{new(false), new(true)}
		}
		for _, saved := range variants {
			status = tt.status
			body = scenarioWriteErrorData(tt.code, saved)
			before := calls.Load()
			result := call(t, ctx, session, "scenario_file_write", map[string]any{"host": "qa", "path": "demo/mappings/a.json", "content": "{}"})
			envelope := scenarioEnvelope(t, result)
			if !result.IsError || envelope.Outcome != "error" || envelope.AdapterError != nil || envelope.HTTPStatus == nil || *envelope.HTTPStatus != status ||
				!sameFilesJSON(t, envelope.Data, body) || calls.Load() != before+1 {
				t.Fatalf("partial result changed/retried: %+v", envelope)
			}
			if err := schema.Validate(result.StructuredContent); err != nil {
				t.Fatalf("documented error rejected: status=%d body=%s: %v", status, body, err)
			}
		}
	}
	// HTTP-адаптер сохраняет исходные поля и точные числа, даже если объект API
	// не соответствует заявленной схеме; состояние не пересобирается.
	status = 500
	body = `{"saved":true,"path":"demo/mappings/a.json","error":{"code":"MAPPING_APPLY_FAILED","message":"failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true,"future":9007199254740993},"precise":9007199254740993}`
	result := call(t, ctx, session, "scenario_file_write", map[string]any{"host": "qa", "path": "file", "content": "{}"})
	envelope := scenarioEnvelope(t, result)
	if envelope.Outcome != "error" || envelope.AdapterError != nil || !sameFilesJSON(t, envelope.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("raw partial state was transformed: %+v", envelope)
	}
	if err := schema.Validate(result.StructuredContent); err == nil {
		t.Fatal("strict error schema was weakened for future fields")
	}
}

func TestScenarioWriteStrictSchemaAndResponseRegression(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("scenario_file_write.output.json"))
	response := resolveToolSchema(t, mustLoadSchema("response_file_write.output.json"))
	if err := validateSchemaJSON(t, schema, schemaSuccess(`{"saved":true,"mappingUpdated":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := validateSchemaJSON(t, response, schemaSuccess(`{"saved":true,"mappingUpdated":true}`)); err == nil {
		t.Fatal("response PUT schema accepted mappingUpdated=true")
	}
	valid := scenarioWriteErrorData("MAPPING_APPLY_FAILED", new(true))
	envelope := func(status int, data string) string {
		return fmt.Sprintf(`{"host":"qa","httpStatus":%d,"outcome":"error","data":%s}`, status, data)
	}
	for _, data := range []string{
		strings.Replace(valid, `"saved":true,`, "", 1),
		strings.Replace(valid, `"saved":true`, `"saved":null`, 1),
		strings.Replace(valid, `"path":"demo/mappings/a.json",`, "", 1),
		strings.Replace(valid, `"activeScenario":null,`, "", 1),
		strings.Replace(valid, `"cleanupRequired":true`, `"cleanupRequired":null`, 1),
		strings.Replace(valid, "11111111-1111-4111-8111-111111111111", "bad-id", 1),
		strings.Replace(valid, `"cleanupRequired":true`, `"cleanupRequired":true,"scenarios":[]`, 1),
		scenarioWriteErrorData("INTERNAL_ERROR", new(false)),
	} {
		if err := validateSchemaJSON(t, schema, envelope(500, data)); err == nil {
			t.Errorf("invalid partial result accepted: %s", data)
		}
	}
	for _, tt := range []struct {
		status int
		body   string
	}{
		{409, scenarioWriteErrorData("MAPPING_ID_CHANGE", nil)},
		{400, scenarioWriteErrorData("INVALID_REQUEST", new(false))},
		{403, scenarioWriteErrorData("REQUEST_ORIGIN_DENIED", new(false))},
		{413, scenarioWriteErrorData("FILE_TOO_LARGE", new(false))},
		{415, scenarioWriteErrorData("UNSUPPORTED_TEXT", new(false))},
		{404, scenarioWriteErrorData("INVALID_MAPPING", nil)},
	} {
		if err := validateSchemaJSON(t, schema, envelope(tt.status, tt.body)); err == nil {
			t.Errorf("wrong error branch accepted: %d %s", tt.status, tt.body)
		}
	}
}
