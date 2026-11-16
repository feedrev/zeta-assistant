package remotetools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"zeta-assistant/internal/api"

	"github.com/google/jsonschema-go/jsonschema"
)

func resolveToolSchema(t *testing.T, value any) *jsonschema.Resolved {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatalf("schema or its references are invalid: %v", err)
	}
	return resolved
}

func validateSchemaJSON(t *testing.T, schema *jsonschema.Resolved, raw string) error {
	t.Helper()
	var value any
	// Повторяем нормализацию JSON из applySchema в SDK: jsonschema-go v0.4.3
	// при проверке типа считает json.Number строкой, поэтому не используем UseNumber.
	// Это только тестовая валидация без повторной сериализации ответа API.
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("invalid test JSON: %v", err)
	}
	return schema.Validate(value)
}

func schemaSuccess(data string) string {
	return `{"host":"qa","httpStatus":200,"outcome":"success","data":` + data + `}`
}

func TestEmbeddedScenarioSchemas(t *testing.T) {
	input := mustLoadSchema("scenarios_list.input.json")
	output := mustLoadSchema("scenarios_list.output.json")
	for name, raw := range map[string]json.RawMessage{"input": input, "output": output} {
		if !json.Valid(raw) {
			t.Fatalf("%s schema is not JSON", name)
		}
		resolveToolSchema(t, raw)
	}
	var got, want any
	if err := json.Unmarshal(input, &got); err != nil {
		t.Fatal(err)
	}
	expected := `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"host":{"type":"string","minLength":1,"description":"Registered alias; omit to use the current host"}},"additionalProperties":false}`
	if err := json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("input contract changed: %s", input)
	}

	input[0] = '!'
	if next := mustLoadSchema("scenarios_list.input.json"); !json.Valid(next) {
		t.Fatal("a caller changed the next registration's schema")
	}
	var root struct {
		Defs map[string]json.RawMessage `json:"$defs"`
	}
	if err := json.Unmarshal(output, &root); err != nil {
		t.Fatal(err)
	}
	if len(root.Defs) != 3 || root.Defs["ScenarioListState"] == nil ||
		root.Defs["InstalledMapping"] == nil || root.Defs["Uuid"] == nil {
		t.Fatalf("missing or unexpected OpenAPI dependency definitions: %+v", root.Defs)
	}
}

func TestScenarioInputJSONSchema(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("scenarios_list.input.json"))
	for _, tt := range []struct {
		raw   string
		valid bool
	}{
		{`{}`, true},
		{`{"host":"qa"}`, true},
		{`{"host":"тестовый хост"}`, true},
		{`{"host":""}`, false},
		{`{"host":null}`, false},
		{`{"host":1}`, false},
		{`{"path":"demo"}`, false},
		{`{"host":"qa","extra":true}`, false},
		{`null`, false},
		{`[]`, false},
	} {
		if err := validateSchemaJSON(t, schema, tt.raw); (err == nil) != tt.valid {
			t.Errorf("%s: valid=%v, error=%v", tt.raw, tt.valid, err)
		}
	}
}

func TestScenarioOutputJSONSchemaValidExamples(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("scenarios_list.output.json"))
	for name, raw := range map[string]string{
		"inactive":            schemaSuccess(`{"activeScenario":null,"installedMappings":[],"cleanupRequired":true,"scenarios":["demo"]}`),
		"active":              schemaSuccess(`{"activeScenario":"demo","installedMappings":[{"id":"11111111-1111-4111-8111-111111111111","sourcePath":"demo/mappings/example.json"}],"cleanupRequired":false,"scenarios":["demo"]}`),
		"empty":               schemaSuccess(`{"activeScenario":null,"installedMappings":[],"cleanupRequired":false,"scenarios":[]}`),
		"HTTP error":          `{"host":"qa","httpStatus":403,"outcome":"error","data":{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}}`,
		"partial API error":   `{"host":"qa","httpStatus":500,"outcome":"error","data":{"error":{"code":"IO_ERROR","message":"failed"},"state":{"activeScenario":null},"saved":false,"integer":9007199254740993}}`,
		"local adapter error": `{"host":null,"httpStatus":null,"outcome":"error","data":null,"adapterError":{"code":"NO_CURRENT_HOST","message":"No host selected"}}`,
		"body timeout":        `{"host":"qa","httpStatus":200,"outcome":"error","data":null,"adapterError":{"code":"HTTP_TIMEOUT","message":"Timeout while reading"}}`,
		"invalid API object":  `{"host":"qa","httpStatus":200,"outcome":"error","data":{"scenarios":[]},"adapterError":{"code":"INVALID_HTTP_RESPONSE","message":"Incomplete state"}}`,
		"absent body":         `{"host":"qa","httpStatus":204,"outcome":"error","data":null}`,
		"unknown null body":   `{"host":"qa","httpStatus":null,"outcome":"unknown","data":null,"adapterError":{"code":"HTTP_TIMEOUT","message":"No response after dispatch"}}`,
		"unknown object":      `{"host":"qa","httpStatus":500,"outcome":"unknown","data":{"state":{"activeScenario":null},"creationStarted":true}}`,
		"size error":          `{"host":"qa","httpStatus":200,"outcome":"error","data":null,"adapterError":{"code":"RESPONSE_TOO_LARGE","message":"Message exceeds limit"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateSchemaJSON(t, schema, raw); err != nil {
				t.Fatalf("valid envelope rejected: %v", err)
			}
		})
	}
}

func TestScenarioOutputJSONSchemaRejectsInvalidSuccess(t *testing.T) {
	schema := resolveToolSchema(t, mustLoadSchema("scenarios_list.output.json"))
	for name, data := range map[string]string{
		"null data":           "null",
		"missing state":       `{}`,
		"missing active":      `{"installedMappings":[],"cleanupRequired":false,"scenarios":[]}`,
		"invalid active":      `{"activeScenario":false,"installedMappings":[],"cleanupRequired":false,"scenarios":[]}`,
		"null mappings":       `{"activeScenario":null,"installedMappings":null,"cleanupRequired":false,"scenarios":[]}`,
		"null mapping":        `{"activeScenario":null,"installedMappings":[null],"cleanupRequired":false,"scenarios":[]}`,
		"short UUID":          `{"activeScenario":null,"installedMappings":[{"id":"1111","sourcePath":"a"}],"cleanupRequired":false,"scenarios":[]}`,
		"missing source":      `{"activeScenario":null,"installedMappings":[{"id":"11111111-1111-4111-8111-111111111111"}],"cleanupRequired":false,"scenarios":[]}`,
		"invalid source":      `{"activeScenario":null,"installedMappings":[{"id":"11111111-1111-4111-8111-111111111111","sourcePath":null}],"cleanupRequired":false,"scenarios":[]}`,
		"missing cleanup":     `{"activeScenario":null,"installedMappings":[],"scenarios":[]}`,
		"null cleanup":        `{"activeScenario":null,"installedMappings":[],"cleanupRequired":null,"scenarios":[]}`,
		"null scenarios":      `{"activeScenario":null,"installedMappings":[],"cleanupRequired":false,"scenarios":null}`,
		"null scenario":       `{"activeScenario":null,"installedMappings":[],"cleanupRequired":false,"scenarios":[null]}`,
		"extra state field":   `{"activeScenario":null,"installedMappings":[],"cleanupRequired":false,"scenarios":[],"future":true}`,
		"extra mapping field": `{"activeScenario":null,"installedMappings":[{"id":"11111111-1111-4111-8111-111111111111","sourcePath":"a","future":true}],"cleanupRequired":false,"scenarios":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateSchemaJSON(t, schema, schemaSuccess(data)); err == nil {
				t.Fatalf("invalid successful data accepted: %s", data)
			}
		})
	}
	for _, raw := range []string{
		`{"host":null,"httpStatus":null,"outcome":"error"}`,
		`{"host":null,"httpStatus":null,"outcome":"other","data":null}`,
		`{"host":null,"httpStatus":"403","outcome":"error","data":null}`,
		`{"host":null,"httpStatus":null,"outcome":"error","data":null,"extra":true}`,
		`{"host":null,"httpStatus":null,"outcome":"error","data":null,"adapterError":{"code":"FAILED"}}`,
	} {
		if err := validateSchemaJSON(t, schema, raw); err == nil {
			t.Fatalf("invalid envelope accepted: %s", raw)
		}
	}
}

func TestRegisteredScenarioSchemasAndActualResults(t *testing.T) {
	ctx, session, store := scenarioSession(t)
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool := tools.Tools[0]
	for name, got := range map[string]any{
		"scenarios_list.input.json":  tool.InputSchema,
		"scenarios_list.output.json": tool.OutputSchema,
	} {
		var expected any
		if err := json.Unmarshal(mustLoadSchema(name), &expected); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, expected) {
			t.Fatalf("advertised %s differs from embedded file", name)
		}
		resolveToolSchema(t, got)
	}
	schema := resolveToolSchema(t, tool.OutputSchema)
	assertResult := func(result any) {
		t.Helper()
		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateSchemaJSON(t, schema, string(raw)); err != nil {
			t.Fatalf("actual structured result violates outputSchema: %s: %v", raw, err)
		}
	}
	local := call(t, ctx, session, "scenarios_list", nil)
	assertResult(local.StructuredContent)
	var status int
	var body string
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		status int
		body   string
	}{
		{200, scenarioState},
		{400, `{"error":{"code":"INVALID_REQUEST","message":"bad"}}`},
		{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"denied"}}`},
		{404, `{"error":{"code":"NOT_FOUND","message":"missing"}}`},
		{500, `{"error":{"code":"IO_ERROR","message":"failed"},"saved":false,"state":{"activeScenario":null},"precise":9007199254740993}`},
		{200, "{"},
		{204, ""},
	} {
		status, body = tt.status, tt.body
		result := call(t, ctx, session, "scenarios_list", map[string]any{"host": "qa"})
		scenarioEnvelope(t, result) // Также проверяет совпадение с текстовой копией и корректность isError.
		assertResult(result.StructuredContent)
	}
}

func TestScenarioJSONPassesSDKWithoutOutputValidation(t *testing.T) {
	// Выходная схема описывает OpenAPI, но HTTP-клиент и нетипизированный
	// обработчик SDK не проверяют поля ответа по этой схеме.
	ctx, session, store := scenarioSession(t)
	body := `{"scenarios":[],"future":9007199254740993,"activeScenario":null,"nested":{"items":[null,false,{},[]]}}`
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, body)
	}))
	defer endpoint.Close()
	if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	result := call(t, ctx, session, "scenarios_list", map[string]any{"host": "qa"})
	envelope := scenarioEnvelope(t, result)
	if result.IsError || envelope.Outcome != "success" || envelope.AdapterError != nil ||
		envelope.Host == nil || *envelope.Host != "qa" || envelope.HTTPStatus == nil ||
		*envelope.HTTPStatus != 200 || string(envelope.Data) != body {
		t.Fatalf("SDK rejected or transformed a valid JSON object: %+v", envelope)
	}
	// Читаем structuredContent и до разбора клиентом через map/float64:
	// результат сервера должен сохранять ту же точность JSON, что и текстовая копия.
	serverResult, err := apiReadResult("qa", api.Response{Status: 200, Data: json.RawMessage(body)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	structured, err := json.Marshal(serverResult.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(structured, []byte("9007199254740993")) {
		t.Fatalf("structuredContent lost integer precision: %s", structured)
	}
	schema := resolveToolSchema(t, mustLoadSchema("scenarios_list.output.json"))
	if err := validateSchemaJSON(t, schema, string(structured)); err == nil {
		t.Fatal("the unchanged OpenAPI schema was silently relaxed")
	} else {
		t.Logf("Schema remains strict; SDK passes JSON without validating it: %v", err)
	}
}
