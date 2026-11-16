package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestMappingReadAcrossHosts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	binary := stdioTestBinary(t, ctx)
	dataDir := t.TempDir()
	const mappingPath = "demo/mappings/policy.json"
	const apiPrefix = "/__zeta/api"
	mappingJSON := func(host string) string {
		return fmt.Sprintf(`{"id":"11111111-1111-4111-8111-111111111111","request":{"method":"GET","url":"/policy"},"response":{"status":200,"body":%q}}`, "response "+host)
	}
	remoteData := map[string]string{"A": mappingJSON("A"), "B": mappingJSON("B"), "C": mappingJSON("C")}
	remoteBefore := maps.Clone(remoteData)
	var traceMu sync.Mutex
	var trace []string
	traceSnapshot := func() []string {
		traceMu.Lock()
		defer traceMu.Unlock()
		return append([]string(nil), trace...)
	}
	servers := map[string]*httptest.Server{}
	for _, host := range []string{"A", "B", "C"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			traceMu.Lock()
			trace = append(trace, host+" "+r.Method+" "+r.URL.RequestURI())
			traceMu.Unlock()
			if r.Method != http.MethodGet {
				t.Errorf("unexpected mutation on %s: %s %s", host, r.Method, r.URL)
				http.Error(w, "read-only fixture", http.StatusMethodNotAllowed)
				return
			}
			if r.Header.Get("Accept") != "application/json" || r.Header.Get("Content-Type") != "" ||
				len(r.Header.Values("X-Zeta-Request")) != 0 {
				t.Errorf("unexpected read headers on %s: %v", host, r.Header)
			}
			for name := range r.Header {
				if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
					t.Errorf("unexpected browser header: %s", name)
				}
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || len(body) != 0 {
				t.Errorf("unexpected read body on %s: %q, %v", host, body, err)
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case apiPrefix + "/files/scenarios":
				if r.URL.RawQuery != "" {
					t.Errorf("unexpected tree query: %s", r.URL.RawQuery)
				}
				fmt.Fprint(w, `{"entries":[{"name":"demo","type":"directory","isScenario":true,"children":[{"name":"mappings","type":"directory","isScenario":false,"children":[{"name":"policy.json","type":"file"}]}]}]}`)
			case apiPrefix + "/files/scenarios/content":
				wantQuery := url.Values{"path": {mappingPath}}.Encode()
				if r.URL.RawQuery != wantQuery {
					t.Errorf("content query: %s, want %s", r.URL.RawQuery, wantQuery)
				}
				if err := json.NewEncoder(w).Encode(map[string]string{"content": remoteData[host]}); err != nil {
					t.Errorf("fixture response: %v", err)
				}
			default:
				t.Errorf("unexpected endpoint on %s: %s", host, r.URL)
				http.Error(w, "unexpected endpoint", http.StatusNotFound)
			}
		}))
		t.Cleanup(server.Close)
		servers[host] = server
	}

	session, closeSession := startStdioSession(t, ctx, binary, dataDir)
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	inputs, outputs := map[string]*jsonschema.Resolved{}, map[string]*jsonschema.Resolved{}
	for _, tool := range listed.Tools {
		inputs[tool.Name] = resolveStdioSchema(t, tool.InputSchema)
		outputs[tool.Name] = resolveStdioSchema(t, tool.OutputSchema)
	}
	call := stdioToolCaller(t, ctx, session, inputs, outputs)
	callLocal := func(name string, args map[string]any) map[string]any {
		t.Helper()
		before := traceSnapshot()
		value := call(name, args, false)
		if after := traceSnapshot(); !reflect.DeepEqual(before, after) {
			t.Fatalf("local tool %s contacted HTTP: %v -> %v", name, before, after)
		}
		return value
	}
	callHTTP := func(name string, args map[string]any, host string) map[string]any {
		t.Helper()
		envelope := call(name, args, false)
		if envelope["host"] != host || envelope["httpStatus"] != float64(200) ||
			envelope["outcome"] != "success" || envelope["adapterError"] != nil {
			t.Fatalf("%s HTTP result: %v", name, envelope)
		}
		return envelope["data"].(map[string]any)
	}
	projectP := callLocal("project_create", map[string]any{"name": "P"})["project"].(map[string]any)
	projectQ := callLocal("project_create", map[string]any{"name": "Q"})["project"].(map[string]any)
	hosts := map[string]map[string]any{}
	for _, alias := range []string{"A", "B", "C"} {
		project := projectP
		if alias == "C" {
			project = projectQ
		}
		hosts[alias] = callLocal("host_add", map[string]any{
			"alias": alias, "projectId": project["id"], "baseUrl": servers[alias].URL + apiPrefix,
		})["host"].(map[string]any)
	}
	settings := callLocal("settings_update", map[string]any{"currentHost": "B"})
	if settings["currentHost"].(map[string]any)["id"] != hosts["B"]["id"] {
		t.Fatalf("initial selection: %v", settings)
	}

	var foundPath string
	tree := callHTTP("scenario_files_tree", map[string]any{"host": "A"}, "A")
	entries := tree["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("unexpected scenario roots: %v", tree)
	}
	scenario := entries[0].(map[string]any)
	if scenario["type"] != "directory" || scenario["isScenario"] != true || len(scenario["children"].([]any)) != 1 {
		t.Fatalf("unexpected scenario: %v", scenario)
	}
	mappings := scenario["children"].([]any)[0].(map[string]any)
	if mappings["name"] != "mappings" || mappings["type"] != "directory" || len(mappings["children"].([]any)) != 1 {
		t.Fatalf("unexpected mappings directory: %v", mappings)
	}
	file := mappings["children"].([]any)[0].(map[string]any)
	if file["type"] != "file" {
		t.Fatalf("unexpected mapping entry: %v", file)
	}
	foundPath = strings.Join([]string{scenario["name"].(string), mappings["name"].(string), file["name"].(string)}, "/")
	if foundPath != mappingPath {
		t.Fatalf("discovered path %q, want %q", foundPath, mappingPath)
	}
	dataA := callHTTP("file_read", map[string]any{"host": "A", "area": "scenarios", "path": foundPath}, "A")
	if dataA["content"] != remoteBefore["A"] {
		t.Fatalf("wrong mapping on A: %v", dataA)
	}

	dataB := callHTTP("file_read", map[string]any{"area": "scenarios", "path": foundPath}, "B")
	if dataB["content"] != remoteBefore["B"] || dataB["content"] == dataA["content"] {
		t.Fatalf("wrong mapping on current host B: %v; A=%v", dataB, dataA)
	}
	if after := callLocal("settings_get", nil); !reflect.DeepEqual(settings, after) {
		t.Fatalf("explicit operations changed current host: %v -> %v", settings, after)
	}
	closeSession()
	wantTrace := []string{
		"A GET " + apiPrefix + "/files/scenarios",
		"A GET " + apiPrefix + "/files/scenarios/content?" + url.Values{"path": {foundPath}}.Encode(),
		"B GET " + apiPrefix + "/files/scenarios/content?" + url.Values{"path": {foundPath}}.Encode(),
	}
	if got := traceSnapshot(); !reflect.DeepEqual(got, wantTrace) {
		t.Fatalf("HTTP trace: %v, want %v", got, wantTrace)
	}
	if !reflect.DeepEqual(remoteData, remoteBefore) {
		t.Fatalf("remote data changed: %v -> %v", remoteBefore, remoteData)
	}
}
