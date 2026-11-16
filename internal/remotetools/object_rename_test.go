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

func objectRenameSession(t *testing.T) (context.Context, *mcp.ClientSession, *config.Store) {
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
	})
}

func renameErrorData(code string, renamed *bool) string {
	message := "failed"
	if code == "REQUEST_ORIGIN_DENIED" {
		message = "Request origin is not permitted"
	}
	if renamed == nil {
		return fmt.Sprintf(`{"error":{"code":%q,"message":%q}}`, code, message)
	}
	path := "group/source.json"
	if *renamed {
		path = "group/server-target.json"
	}
	return fmt.Sprintf(`{"renamed":%t,"path":%q,"error":{"code":%q,"message":%q},"state":{"activeScenario":null,"installedMappings":[{"id":"11111111-1111-4111-8111-111111111111","sourcePath":"group/server-target.json"}],"cleanupRequired":true}}`, *renamed, path, code, message)
}

func TestObjectRenamePublishedSchemas(t *testing.T) {
	ctx, session, _ := objectRenameSession(t)
	result, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 15 {
		t.Fatalf("expected existing tools plus rename: %+v", result.Tools)
	}
	found := false
	for _, tool := range result.Tools {
		if tool.Name != "object_rename" {
			continue
		}
		found = true
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint || tool.Annotations.IdempotentHint {
			t.Fatalf("mutation annotations missing: %+v", tool.Annotations)
		}
		for side, value := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
			var expected any
			if err := json.Unmarshal(mustLoadSchema("object_rename."+side+".json"), &expected); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(value, expected) {
				t.Fatalf("published %s schema differs", side)
			}
			resolveToolSchema(t, value)
		}
	}
	if !found {
		t.Fatal("rename tool not registered")
	}
}

func TestObjectRenameInputSchema(t *testing.T) {
	input := resolveToolSchema(t, mustLoadSchema("object_rename.input.json"))
	for _, area := range []string{"scenarios", "responses"} {
		for _, name := range []string{"new.txt", "новое %2F + & #.json", " name ", "...", "a..b", "CON", "ab:c", "\u2007", "a\u2028b", "mappings"} {
			if err := input.Validate(map[string]any{"area": area, "path": "group/source.json", "newName": name}); err != nil {
				t.Errorf("valid ObjectName rejected: %q: %v", name, err)
			}
		}
		for _, name := range []string{"", " ", ".", "..", "a/b", "/a", "a/", "a\\b", "C:file", "z:", "\u1680", "\u2000", " \u2028 "} {
			if err := input.Validate(map[string]any{"area": area, "path": "group/source.json", "newName": name}); err == nil {
				t.Errorf("invalid ObjectName accepted: %q", name)
			}
		}
		for r := rune(0); r <= 0x9f; r++ {
			if r > 0x1f && r < 0x7f {
				continue
			}
			if err := input.Validate(map[string]any{"area": area, "path": "group/source.json", "newName": "a" + string(r) + "b"}); err == nil {
				t.Errorf("name control U+%04X accepted", r)
			}
		}
	}
	for _, path := range []string{"", ".", "..", "/file", "file/", "a//file", "./file", "a/./file", "a/../file", " ", "a/ ", "C:file", "a\\file"} {
		if err := input.Validate(map[string]any{"area": "scenarios", "path": path, "newName": "new"}); err == nil {
			t.Errorf("invalid ObjectPath accepted: %q", path)
		}
	}
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"area":"scenarios","path":"file"}`,
		`{"area":"scenarios","newName":"new"}`, `{"path":"file","newName":"new"}`,
		`{"area":"other","path":"file","newName":"new"}`,
		`{"area":"scenarios","path":"file","newName":null}`,
		`{"area":"scenarios","path":"file","newName":1}`,
		`{"area":"scenarios","path":"file","newName":"new","type":"file"}`,
		`{"area":"scenarios","path":"file","newName":"new","host":null}`,
		`{"area":"scenarios","path":"file","newName":"new","headers":{}}`,
	} {
		if err := validateSchemaJSON(t, input, raw); err == nil {
			t.Errorf("invalid input accepted: %s", raw)
		}
	}
}

func TestObjectRenameOutputSchema(t *testing.T) {
	output := resolveToolSchema(t, mustLoadSchema("object_rename.output.json"))
	for _, data := range []string{`{"path":"group/new"}`, `{"path":"server\\native\\name"}`, `{"path":""}`} {
		if err := validateSchemaJSON(t, output, createEnvelopeJSON(200, "success", data)); err != nil {
			t.Errorf("overlapping success union rejected: %v", err)
		}
	}
	for _, data := range []string{`{}`, `null`, `{"path":null}`, `{"path":1}`, `{"path":"new","renamed":true}`, `{"oldPath":"old","newPath":"new"}`} {
		if err := validateSchemaJSON(t, output, createEnvelopeJSON(200, "success", data)); err == nil {
			t.Errorf("invalid success accepted: %s", data)
		}
	}
	if err := validateSchemaJSON(t, output, createEnvelopeJSON(201, "success", `{"path":"new"}`)); err == nil {
		t.Fatal("rename accepted success status 201")
	}
	partial := renameErrorData("MAPPING_RENAME_APPLY_FAILED", new(true))
	for _, data := range []string{
		strings.Replace(partial, `"renamed":true,`, "", 1),
		strings.Replace(partial, `"renamed":true`, `"renamed":null`, 1),
		strings.Replace(partial, `"activeScenario":null,`, "", 1),
		strings.Replace(partial, `"cleanupRequired":true`, `"cleanupRequired":true,"scenarios":[]`, 1),
		renameErrorData("INTERNAL_ERROR", new(false)),
		renameErrorData("SCENARIO_RENAME_STOP_FAILED", nil),
	} {
		if err := validateSchemaJSON(t, output, createEnvelopeJSON(500, "error", data)); err == nil {
			t.Errorf("invalid partial accepted: %s", data)
		}
	}
	for _, raw := range []string{
		`{"host":null,"httpStatus":null,"outcome":"error","data":null,"adapterError":{"code":"INVALID_ARGUMENT","message":"bad"}}`,
		`{"host":"qa","httpStatus":200,"outcome":"unknown","data":null,"adapterError":{"code":"HTTP_TIMEOUT","message":"lost"}}`,
	} {
		if err := validateSchemaJSON(t, output, raw); err != nil {
			t.Errorf("existing envelope rejected: %v", err)
		}
	}
}

func TestObjectRenameLocalErrorsBeforeHTTP(t *testing.T) {
	ctx, session, store := objectRenameSession(t)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{}`, `[]`, `null`,
		`{"area":"responses","path":"file","newName":"new/path","host":"missing"}`,
		`{"area":"scenarios","path":"a//file","newName":"new","host":"qa"}`,
		`{"area":"scenarios","path":"file","newName":"..","host":"qa"}`,
		`{"area":"scenarios","path":"file","newName":" ","host":"qa"}`,
		`{"area":"scenarios","path":"file","newName":null,"host":"qa"}`,
		`{"area":"scenarios","path":"file","newName":"new","content":"","host":"qa"}`,
		`{"area":"scenarios","path":"file","newName":"new","url":"http://example.test","host":"qa"}`,
		`{"area":"scenarios","path":"file","newName":"new","host":" "}`,
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "object_rename", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		envelope := scenarioEnvelope(t, result)
		if envelope.Outcome != "error" || envelope.AdapterError == nil || envelope.AdapterError.Code != "INVALID_ARGUMENT" || envelope.Host != nil || envelope.HTTPStatus != nil {
			t.Fatalf("invalid argument reached host/HTTP: %s / %+v", raw, envelope)
		}
	}
	for _, tt := range []struct{ host, code string }{{"", "NO_CURRENT_HOST"}, {"missing", "HOST_NOT_FOUND"}} {
		args := map[string]any{"area": "scenarios", "path": "file", "newName": "new"}
		if tt.host != "" {
			args["host"] = tt.host
		}
		envelope := scenarioEnvelope(t, call(t, ctx, session, "object_rename", args))
		if envelope.Outcome != "error" || envelope.AdapterError == nil || envelope.AdapterError.Code != tt.code {
			t.Fatalf("host failure lost: %+v", envelope)
		}
	}
	breakConfig(t)
	envelope := scenarioEnvelope(t, call(t, ctx, session, "object_rename", map[string]any{"area": "responses", "path": "file", "newName": "new", "host": "qa"}))
	if envelope.AdapterError == nil || envelope.AdapterError.Code != "LOCAL_STORAGE_ERROR" || calls.Load() != 0 {
		t.Fatalf("local failures dispatched HTTP: %+v", envelope)
	}
}

func TestObjectRenameBothAreasAndHosts(t *testing.T) {
	ctx, session, store := objectRenameSession(t)
	var calls atomic.Int64
	path := "группа/старое %2F + & #.json"
	var area, prefix, newName string
	returned := `{"path":"server\\returned\\имя.json"}`
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "PATCH" || r.URL.Path != prefix+"/files/"+area || r.URL.RawQuery != "" {
			t.Errorf("hidden/wrong operation: %s %s", r.Method, r.URL)
		}
		if h := r.Header.Values("X-Zeta-Request"); len(h) != 1 || h[0] != "1" {
			t.Errorf("marker: %v", h)
		}
		if r.Header.Get("Accept") != "application/json" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("JSON headers: %v", r.Header)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || body["path"] != path || body["newName"] != newName {
			t.Errorf("body changed: %+v, %v", body, err)
		}
		fmt.Fprint(w, returned)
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
	schema := resolveToolSchema(t, mustLoadSchema("object_rename.output.json"))
	for _, a := range []string{"scenarios", "responses"} {
		area = a
		for _, alias := range []string{"admin", "public"} {
			prefix = "/__admin/zeta/api"
			if alias == "public" {
				prefix = "/__zeta/api"
			}
			for _, name := range []string{"новое %2F + & #.json", " name ", "..."} {
				newName = name
				args := map[string]any{"area": area, "path": path, "newName": newName}
				if alias == "public" {
					args["host"] = alias
				}
				before := calls.Load()
				result := call(t, ctx, session, "object_rename", args)
				envelope := scenarioEnvelope(t, result)
				if result.IsError || envelope.Outcome != "success" || envelope.Host == nil || *envelope.Host != alias || envelope.HTTPStatus == nil || *envelope.HTTPStatus != 200 ||
					!sameFilesJSON(t, envelope.Data, returned) || calls.Load() != before+1 {
					t.Fatalf("rename result changed/retried: %+v", envelope)
				}
				if err := schema.Validate(result.StructuredContent); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	settings, err := store.GetSettings(ctx)
	if err != nil || settings.CurrentHost == nil || settings.CurrentHost.Alias != "admin" {
		t.Fatalf("explicit host changed current: %+v, %v", settings, err)
	}
}

func TestObjectRenameOrdinaryAndPartialErrors(t *testing.T) {
	ctx, session, store := objectRenameSession(t)
	var status int
	var body string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "PATCH" {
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
	schema := resolveToolSchema(t, mustLoadSchema("object_rename.output.json"))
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
				{409, "MAPPING_ID_CONFLICT", true},
				{413, "FILE_TOO_LARGE", false},
				{415, "UNSUPPORTED_TEXT", false},
				{422, "INVALID_MAPPING", false},
				{422, "INVALID_MAPPING", true},
				{500, "SCENARIO_RENAME_STOP_FAILED", true},
				{500, "MAPPING_RENAME_APPLY_FAILED", true},
				{500, "IO_ERROR", true},
			}...)
		}
		for _, tt := range cases {
			variants := []*bool{nil}
			if tt.partial {
				variants = []*bool{new(false), new(true)}
			}
			for _, renamed := range variants {
				status = tt.status
				body = renameErrorData(tt.code, renamed)
				before := calls.Load()
				result := call(t, ctx, session, "object_rename", map[string]any{"area": area, "path": "group/source.json", "newName": "target.json", "host": "qa"})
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
	status = 500
	body = `{"renamed":true,"path":"group/new.json","error":{"code":"MAPPING_RENAME_APPLY_FAILED","message":"failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true,"future":9007199254740993},"precise":9007199254740993}`
	result := call(t, ctx, session, "object_rename", map[string]any{"area": "scenarios", "path": "group/source.json", "newName": "new.json", "host": "qa"})
	envelope := scenarioEnvelope(t, result)
	if envelope.Outcome != "error" || !sameFilesJSON(t, envelope.Data, body) || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
		t.Fatalf("partial state/numbers changed: %+v", envelope)
	}
	if err := schema.Validate(result.StructuredContent); err == nil {
		t.Fatal("strict error schema accepted future fields")
	}
}

func TestObjectRenameMCPUncertainResponses(t *testing.T) {
	ctx, session, store := objectRenameSession(t)
	var responseMu sync.Mutex
	var status int
	var body, action string
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responseMu.Lock()
		status, body, action := status, body, action
		responseMu.Unlock()
		calls.Add(1)
		if r.Method != "PATCH" {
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
		cases := []struct {
			status             int
			body, action, code string
		}{
			{201, `{"path":"new"}`, "", "UNEXPECTED_HTTP_STATUS"},
			{307, `{"future":null}`, "", "UNEXPECTED_HTTP_STATUS"},
			{200, "{", "", "INVALID_HTTP_RESPONSE"},
			{500, `{"future":null}`, "", "INVALID_HTTP_RESPONSE"},
			{0, "", "disconnect", "HTTP_TRANSPORT_ERROR"},
			{200, "x", "overflow", "RESPONSE_TOO_LARGE"},
		}
		if area == "responses" {
			for _, s := range []int{413, 415, 422} {
				cases = append(cases, struct {
					status             int
					body, action, code string
				}{s, `{"error":{"code":"INVALID_MAPPING","message":"unexpected"}}`, "", "UNEXPECTED_HTTP_STATUS"})
			}
		}
		for _, tt := range cases {
			responseMu.Lock()
			status, body, action = tt.status, tt.body, tt.action
			responseMu.Unlock()
			before := calls.Load()
			result := call(t, ctx, session, "object_rename", map[string]any{"area": area, "path": "file", "newName": "new", "host": "qa"})
			envelope := scenarioEnvelope(t, result)
			if !result.IsError || envelope.Outcome != "unknown" || envelope.AdapterError == nil || envelope.AdapterError.Code != tt.code || calls.Load() != before+1 {
				t.Fatalf("uncertain PATCH changed/retried: %+v", envelope)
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

func TestResponseRenameDoesNotRepairMappings(t *testing.T) {
	ctx, session, store := objectRenameSession(t)
	mapping := `{"request":{"url":"/demo"},"response":{"bodyFileName":"responses/source.txt"}}`
	original := mapping
	files := map[string]bool{"responses/source.txt": true}
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// Ошибочное исправление через адрес записи сценария изменило бы mapping
		// на тестовом сервере; тест должен это обнаружить.
		if r.Method == "PUT" && r.URL.Path == "/__zeta/api/files/scenarios/content" {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			mapping = body["content"]
			fmt.Fprint(w, `{"saved":true,"mappingUpdated":true}`)
			return
		}
		if r.Method != "PATCH" || r.URL.Path != "/__zeta/api/files/responses" {
			t.Errorf("unexpected mapping/runtime operation: %s %s", r.Method, r.URL)
			w.WriteHeader(500)
			return
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || body["path"] != "responses/source.txt" || body["newName"] != "renamed.txt" {
			t.Errorf("rename body changed: %+v, %v", body, err)
		}
		delete(files, "responses/source.txt")
		files["responses/renamed.txt"] = true
		fmt.Fprint(w, `{"path":"responses/renamed.txt"}`)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	result := call(t, ctx, session, "object_rename", map[string]any{"area": "responses", "path": "responses/source.txt", "newName": "renamed.txt", "host": "qa"})
	if result.IsError || mapping != original || files["responses/source.txt"] || !files["responses/renamed.txt"] || calls.Load() != 1 {
		t.Fatalf("mapping/reference was repaired or hidden call made: %s, calls=%d", mapping, calls.Load())
	}
	scenarioEnvelope(t, result)
}

func TestObjectRenameCancellationOutcome(t *testing.T) {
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
			response, adapterError := client.RenameObject(ctx, endpoint.URL, "scenarios", "file", "new")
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
