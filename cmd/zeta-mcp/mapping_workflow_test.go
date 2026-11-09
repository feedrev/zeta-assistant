package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"zeta-assistant/internal/localdb"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestMappingReadAndRemember(t *testing.T) {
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

	db, err := sql.Open("sqlite", filepath.Join(dataDir, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	summary := " Policy: ответ A; карточка сохранена явно. "
	title := " Policy — mapping на A "
	noteBody := "GET /policy на A возвращает response A.\nСодержимое на других хостах нужно читать отдельно."
	var foundPath, source string
	checkLocalState := func(stage string, card, note map[string]any) {
		t.Helper()
		var cards, notes int
		if err := db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM resource_index), (SELECT count(*) FROM knowledge)").Scan(&cards, &notes); err != nil {
			t.Fatal(err)
		}
		wantCards, wantNotes := 0, 0
		if card != nil {
			wantCards = 1
		}
		if note != nil {
			wantNotes = 1
		}
		if cards != wantCards || notes != wantNotes {
			t.Fatalf("%s local counts: index=%d knowledge=%d, want %d/%d", stage, cards, notes, wantCards, wantNotes)
		}
		if card != nil {
			var hostID int64
			var got localdb.IndexEntry
			if err := db.QueryRowContext(ctx, "SELECT host_id,area,path,kind,summary,updated_at,last_seen_at FROM resource_index").
				Scan(&hostID, &got.Area, &got.Path, &got.Kind, &got.Summary, &got.UpdatedAt, &got.LastSeenAt); err != nil {
				t.Fatal(err)
			}
			want := localdb.IndexEntry{Area: "scenarios", Path: foundPath, Kind: "mapping", Summary: &summary, UpdatedAt: card["updatedAt"].(string)}
			if hostID != int64(hosts["A"]["id"].(float64)) || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s stored card: host=%d entry=%+v, want %+v", stage, hostID, got, want)
			}
		}
		if note != nil {
			var projectID int64
			var got localdb.KnowledgeEntry
			var sources string
			if err := db.QueryRowContext(ctx, "SELECT id,project_id,area,path,title,body,sources,updated_at FROM knowledge").
				Scan(&got.ID, &projectID, &got.Area, &got.Path, &got.Title, &got.Body, &sources, &got.UpdatedAt); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(sources), &got.Sources); err != nil {
				t.Fatal(err)
			}
			want := localdb.KnowledgeEntry{ID: int64(note["id"].(float64)), Area: new("scenarios"), Path: &foundPath,
				Title: title, Body: noteBody, Sources: []string{source}, UpdatedAt: note["updatedAt"].(string)}
			wantSources, err := json.Marshal(want.Sources)
			if err != nil {
				t.Fatal(err)
			}
			if projectID != int64(projectP["id"].(float64)) || !reflect.DeepEqual(got, want) || sources != string(wantSources) {
				t.Fatalf("%s stored knowledge: project=%d entry=%+v sources=%s, want %+v", stage, projectID, got, sources, want)
			}
		}
	}
	checkLocalState("initial", nil, nil)
	missing := callLocal("index_find", map[string]any{"host": "A", "q": "policy"})
	if len(missing["entries"].([]any)) != 0 || missing["hasMore"] != false || missing["host"].(map[string]any)["id"] != hosts["A"]["id"] {
		t.Fatalf("initial index search: %v", missing)
	}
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
	checkLocalState("after HTTP reads", nil, nil)

	indexResult := callLocal("index_put", map[string]any{
		"host": "A", "area": "scenarios", "path": foundPath, "kind": "mapping", "summary": summary,
	})
	card := indexResult["entry"].(map[string]any)
	if card["area"] != "scenarios" || card["path"] != foundPath || card["kind"] != "mapping" ||
		card["summary"] != summary || card["lastSeenAt"] != nil || indexResult["host"].(map[string]any)["id"] != hosts["A"]["id"] {
		t.Fatalf("explicit card: %v", indexResult)
	}
	checkLocalState("after index_put", card, nil)
	source = "host=A; " + servers["A"].URL + apiPrefix + "/files/scenarios/content?" + url.Values{"path": {foundPath}}.Encode()
	knowledgeResult := callLocal("knowledge_put", map[string]any{
		"host": "A", "area": "scenarios", "path": foundPath, "title": title, "body": noteBody, "sources": []string{source},
	})
	note := knowledgeResult["entry"].(map[string]any)
	if note["id"].(float64) <= 0 || note["area"] != "scenarios" || note["path"] != foundPath ||
		note["title"] != title || note["body"] != noteBody || !reflect.DeepEqual(note["sources"], []any{source}) ||
		knowledgeResult["host"].(map[string]any)["projectId"] != projectP["id"] {
		t.Fatalf("explicit knowledge: %v", knowledgeResult)
	}
	for _, entry := range []map[string]any{card, note} {
		stamp := entry["updatedAt"].(string)
		parsed, err := time.Parse("2006-01-02T15:04:05.000Z", stamp)
		if err != nil || parsed.UTC().Format("2006-01-02T15:04:05.000Z") != stamp {
			t.Fatalf("invalid actual timestamp %q: %v", stamp, err)
		}
	}
	checkLocalState("after knowledge_put", card, note)
	for _, alias := range []string{"A", "B", "C"} {
		index := callLocal("index_find", map[string]any{"host": alias, "q": "policy"})
		knowledge := callLocal("knowledge_find", map[string]any{"host": alias, "q": "policy"})
		wantIndex, wantKnowledge := []any{}, []any{}
		if alias == "A" {
			wantIndex = append(wantIndex, card)
		}
		if alias != "C" {
			wantKnowledge = append(wantKnowledge, note)
		}
		for _, page := range []map[string]any{index, knowledge} {
			host := page["host"].(map[string]any)
			if host["id"] != hosts[alias]["id"] || host["alias"] != alias ||
				host["projectId"] != hosts[alias]["projectId"] || host["baseUrl"] != hosts[alias]["baseUrl"] ||
				page["hasMore"] != false || page["limit"] != float64(20) || page["offset"] != float64(0) {
				t.Fatalf("wrong context/page for %s: %v", alias, page)
			}
		}
		if !reflect.DeepEqual(index["entries"], wantIndex) || !reflect.DeepEqual(knowledge["entries"], wantKnowledge) {
			t.Fatalf("scope leak for %s: index=%v knowledge=%v", alias, index, knowledge)
		}
	}

	dataB := callHTTP("file_read", map[string]any{"area": "scenarios", "path": foundPath}, "B")
	if dataB["content"] != remoteBefore["B"] || dataB["content"] == dataA["content"] {
		t.Fatalf("wrong mapping on current host B: %v; A=%v", dataB, dataA)
	}
	if after := callLocal("settings_get", nil); !reflect.DeepEqual(settings, after) {
		t.Fatalf("explicit operations changed current host: %v -> %v", settings, after)
	}
	closeSession()
	checkLocalState("after B read and process exit", card, note)
	var currentHostID int64
	if err := db.QueryRowContext(ctx, "SELECT current_host_id FROM settings WHERE id=1").Scan(&currentHostID); err != nil {
		t.Fatal(err)
	}
	if currentHostID != int64(hosts["B"]["id"].(float64)) {
		t.Fatalf("stored current host ID=%d, want %v", currentHostID, hosts["B"]["id"])
	}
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
