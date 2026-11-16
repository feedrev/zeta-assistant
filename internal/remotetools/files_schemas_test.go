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
)

func TestFilesTreeEmbeddedSchemas(t *testing.T) {
	ctx, session, _ := filesSession(t)
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]any{}
	for _, tool := range listed.Tools {
		tools[tool.Name+".input"] = tool.InputSchema
		tools[tool.Name+".output"] = tool.OutputSchema
	}
	var expectedInput any
	if err := json.Unmarshal(mustLoadSchema("scenarios_list.input.json"), &expectedInput); err != nil {
		t.Fatal(err)
	}
	for _, stem := range []string{"scenario_files_tree", "response_files_tree"} {
		for _, kind := range []string{"input", "output"} {
			raw := mustLoadSchema(stem + "." + kind + ".json")
			var expected any
			if err := json.Unmarshal(raw, &expected); err != nil {
				t.Fatal(err)
			}
			resolveToolSchema(t, raw)
			advertised := tools[stem+"."+kind]
			if !reflect.DeepEqual(advertised, expected) {
				t.Fatalf("advertised %s.%s schema differs from embedded JSON", stem, kind)
			}
			resolveToolSchema(t, advertised)
			if kind == "input" {
				if !reflect.DeepEqual(expected, expectedInput) {
					t.Fatalf("%s must accept exactly optional host", stem)
				}
				schema := resolveToolSchema(t, raw)
				for _, input := range []string{`{}`, `{"host":"qa"}`} {
					if err := validateSchemaJSON(t, schema, input); err != nil {
						t.Fatal(err)
					}
				}
				for _, input := range []string{`{"area":"scenarios"}`, `{"host":null}`, `{"host":1}`, `{"host":""}`, `{"path":"demo"}`} {
					if err := validateSchemaJSON(t, schema, input); err == nil {
						t.Fatalf("%s accepted invalid input: %s", stem, input)
					}
				}
			}
		}
	}
}

func TestFilesTreeOutputSchemas(t *testing.T) {
	for _, stem := range []string{"scenario_files_tree", "response_files_tree"} {
		t.Run(stem, func(t *testing.T) {
			schema := resolveToolSchema(t, mustLoadSchema(stem+".output.json"))
			examples := []string{
				`{"entries":[]}`,
				`{"entries":[{"name":"reply.txt","type":"file"}]}`,
				`{"entries":[{"name":"папка","type":"directory","children":[{"name":"вложенный","type":"directory","children":[],"isScenario":false},{"name":"a.txt","type":"file"}],"isScenario":false}]}`,
			}
			scenario := `{"entries":[{"name":"demo","type":"directory","children":[{"name":"mappings","type":"directory","children":[{"name":"example.json","type":"file"}],"isScenario":false}],"isScenario":true}]}`
			if stem == "scenario_files_tree" {
				examples = append(examples, scenario)
			} else if err := validateSchemaJSON(t, schema, schemaSuccess(scenario)); err == nil {
				t.Fatal("response directory isScenario:true was accepted")
			}
			for _, body := range examples {
				if err := validateSchemaJSON(t, schema, schemaSuccess(body)); err != nil {
					t.Fatalf("valid tree rejected: %s: %v", body, err)
				}
			}
			for _, body := range []string{
				"null", `{}`, `{"entries":null}`, `{"entries":[null]}`,
				`{"entries":[{"type":"file"}]}`,
				`{"entries":[{"name":"a","type":"other"}]}`,
				`{"entries":[{"name":"a","type":"file","children":null}]}`,
				`{"entries":[{"name":"a","type":"file","isScenario":false}]}`,
				`{"entries":[{"name":"a","type":"directory","isScenario":false}]}`,
				`{"entries":[{"name":"a","type":"directory","children":null,"isScenario":false}]}`,
				`{"entries":[{"name":"a","type":"directory","children":[]}]}`,
				`{"entries":[],"future":true}`,
				`{"entries":[{"name":"a","type":"file","future":true}]}`,
			} {
				if err := validateSchemaJSON(t, schema, schemaSuccess(body)); err == nil {
					t.Fatalf("strict OpenAPI contract was relaxed: %s", body)
				}
			}
			nestedScenario := `{"entries":[{"name":"a","type":"directory","children":[{"name":"b","type":"directory","children":[],"isScenario":true}],"isScenario":false}]}`
			err := validateSchemaJSON(t, schema, schemaSuccess(nestedScenario))
			if (err == nil) != (stem == "scenario_files_tree") {
				t.Fatalf("incorrect recursive isScenario constraint: %v", err)
			}

			for _, raw := range []string{
				`{"host":"qa","httpStatus":403,"outcome":"error","data":{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"denied"}}}`,
				`{"host":"qa","httpStatus":500,"outcome":"error","data":{"error":{"code":"IO_ERROR","message":"failed"},"state":{"activeScenario":null},"saved":false,"precise":9007199254740993}}`,
				`{"host":null,"httpStatus":null,"outcome":"error","data":null,"adapterError":{"code":"NO_CURRENT_HOST","message":"Select a host"}}`,
				`{"host":"qa","httpStatus":200,"outcome":"error","data":null,"adapterError":{"code":"RESPONSE_TOO_LARGE","message":"Too large"}}`,
				`{"host":"qa","httpStatus":200,"outcome":"error","data":{"entries":null},"adapterError":{"code":"INVALID_HTTP_RESPONSE","message":"Invalid response"}}`,
				`{"host":"qa","httpStatus":null,"outcome":"unknown","data":null,"adapterError":{"code":"HTTP_TIMEOUT","message":"No response"}}`,
			} {
				if err := validateSchemaJSON(t, schema, raw); err != nil {
					t.Fatalf("error/unknown envelope rejected: %s: %v", raw, err)
				}
			}
		})
	}
}

func TestFilesTreesPassJSONWithoutSubjectValidation(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		t.Run(area, func(t *testing.T) {
			ctx, session, store := filesSession(t)
			body := `{"entries":[{"name":"a","type":"directory","children":[{"name":"b","type":"file","children":null}],"isScenario":true}],"future":9007199254740993,"nullable":null}`
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/__zeta/api/files/"+area {
					t.Errorf("wrong endpoint: %s", r.URL.Path)
				}
				fmt.Fprint(w, body)
			}))
			defer endpoint.Close()
			if _, err := addFixtureHost(ctx, store, "qa", endpoint.URL+"/__zeta/api"); err != nil {
				t.Fatal(err)
			}
			result := call(t, ctx, session, treeToolName(area), map[string]any{"host": "qa"})
			envelope := scenarioEnvelope(t, result)
			if result.IsError || envelope.Outcome != "success" || envelope.AdapterError != nil || string(envelope.Data) != body {
				t.Fatalf("thin client or SDK validated/transformed subject fields: %+v", envelope)
			}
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
			stem := treeToolName(area)
			schema := resolveToolSchema(t, mustLoadSchema(stem+".output.json"))
			if err := validateSchemaJSON(t, schema, string(structured)); err == nil {
				t.Fatal("OpenAPI schema was relaxed to accept arbitrary server fields")
			} else {
				t.Logf("Schema remains strict; thin HTTP/SDK pass-through does not validate subject data: %v", err)
			}
		})
	}
}
