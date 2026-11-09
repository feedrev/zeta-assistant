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

	"github.com/google/jsonschema-go/jsonschema"
)

type unmatchedWriteMode int

const (
	unmatchedWriteSuccess unmatchedWriteMode = iota
	unmatchedWritePartialFailure
	unmatchedWriteUnknown
)

func TestUnmatchedRequestToMapping(t *testing.T) {
	runUnmatchedRequestToMapping(t, unmatchedWriteSuccess)
}

func TestUnmatchedRequestToMappingPartialWriteFailure(t *testing.T) {
	runUnmatchedRequestToMapping(t, unmatchedWritePartialFailure)
}

func TestUnmatchedRequestToMappingUnknownWrite(t *testing.T) {
	runUnmatchedRequestToMapping(t, unmatchedWriteUnknown)
}

func runUnmatchedRequestToMapping(t *testing.T, mode unmatchedWriteMode) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	binary := stdioTestBinary(t, ctx)
	dataDir := t.TempDir()
	const (
		apiPrefix    = "/__zeta/api"
		eventID      = "22222222-2222-4222-8222-222222222222"
		mappingID    = "11111111-1111-4111-8111-111111111111"
		targetPath   = "demo/mappings/from-journal.json"
		existingPath = "demo/reference.txt"
		mappingJSON  = `{
  "id": "11111111-1111-4111-8111-111111111111",
  "request": {"method": "GET", "url": "/policy"},
  "response": {"status": 200, "body": "Полис готов"}
}
`
	)
	summaryJSON := fmt.Sprintf(`{"id":%q,"timestamp":"2026-11-05T10:00:00Z","noScenario":true,"method":"GET","url":"/policy","status":404,"matched":false}`, eventID)
	detailJSON := fmt.Sprintf(`{"id":%q,"timestamp":"2026-11-05T10:00:00Z","noScenario":true,"method":"GET","url":"/policy","status":404,"matched":false,"request":{"timestamp":"2026-11-05T10:00:00Z","method":"GET","url":"/policy","headers":{"Accept":["application/json"]}},"response":{"status":404,"headers":{"Content-Type":["text/plain;charset=utf-8"]},"body":"No matching mapping"}}`, eventID)

	var fixtureMu sync.Mutex
	files := map[string]string{existingPath: "Контрольный файл — не изменять.\n"}
	directories := map[string]bool{"demo": true, "demo/mappings": true}
	journal := map[string]string{eventID: detailJSON}
	type runtimeState struct {
		ActiveScenario    *string
		InstalledMappings []map[string]string
		CleanupRequired   bool
	}
	initialRuntime := runtimeState{InstalledMappings: []map[string]string{}}
	if mode == unmatchedWritePartialFailure {
		// noScenario относится к исторической записи журнала, а не к текущему runtime.
		initialRuntime.ActiveScenario = new("demo")
	}
	runtime := initialRuntime
	partialErrorJSON := fmt.Sprintf(`{"saved":true,"path":%q,"error":{"code":"MAPPING_APPLY_FAILED","message":"Native mapping update failed; runtime cleanup failed: native reset failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true}}`, targetPath)
	var trace []string
	type remoteSnapshot struct {
		files       map[string]string
		directories map[string]bool
		journal     map[string]string
		runtime     runtimeState
		trace       []string
	}
	snapshotRemote := func() remoteSnapshot {
		fixtureMu.Lock()
		defer fixtureMu.Unlock()
		return remoteSnapshot{maps.Clone(files), maps.Clone(directories), maps.Clone(journal),
			runtime, append([]string(nil), trace...)}
	}
	initialRemote := snapshotRemote()
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixtureMu.Lock()
		defer fixtureMu.Unlock()
		trace = append(trace, r.Method+" "+r.URL.RequestURI())
		mutation := r.Method == http.MethodPost || r.Method == http.MethodPut
		marker := r.Header.Values("X-Zeta-Request")
		if r.Header.Get("Accept") != "application/json" {
			t.Errorf("unexpected Accept header: %v", r.Header)
		}
		if mutation {
			if !reflect.DeepEqual(marker, []string{"1"}) || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("mutation headers: %v", r.Header)
			}
		} else if len(marker) != 0 || r.Header.Get("Content-Type") != "" {
			t.Errorf("read headers: %v", r.Header)
		}
		for name := range r.Header {
			if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
				t.Errorf("unexpected browser header: %s", name)
			}
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read fixture request: %v", err)
			http.Error(w, "cannot read body", http.StatusBadRequest)
			return
		}
		if !mutation && len(body) != 0 {
			t.Errorf("read request body: %q", body)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + apiPrefix + "/requests":
			wantQuery := url.Values{"unmatched": {"true"}, "noScenario": {"true"}, "limit": {"1"}, "offset": {"0"}}.Encode()
			if r.URL.RawQuery != wantQuery {
				t.Errorf("journal query: %s, want %s", r.URL.RawQuery, wantQuery)
			}
			if len(journal) != 1 || journal[eventID] != detailJSON {
				t.Errorf("journal changed before listing: %v", journal)
			}
			json.NewEncoder(w).Encode(map[string]any{"requests": []json.RawMessage{json.RawMessage(summaryJSON)},
				"hasMore": false, "total": 1, "limit": 1, "offset": 0, "scenarios": []string{}})
		case "GET " + apiPrefix + "/requests/" + eventID:
			if r.URL.RawQuery != "" {
				t.Errorf("detail query: %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, journal[eventID])
		case "POST " + apiPrefix + "/files/scenarios":
			var fields map[string]string
			want := map[string]string{"path": targetPath, "type": "file"}
			if err := json.Unmarshal(body, &fields); err != nil || !reflect.DeepEqual(fields, want) || r.URL.RawQuery != "" {
				t.Errorf("create request: %q, %v, query=%s", body, err, r.URL.RawQuery)
				http.Error(w, "unexpected create request", http.StatusBadRequest)
				return
			}
			if _, exists := files[targetPath]; exists || !directories["demo/mappings"] {
				t.Errorf("create repeated or parent missing: files=%v directories=%v", files, directories)
				http.Error(w, "invalid creation state", http.StatusConflict)
				return
			}
			files[targetPath] = ""
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(want)
		case "PUT " + apiPrefix + "/files/scenarios/content":
			var fields map[string]string
			want := map[string]string{"path": targetPath, "content": mappingJSON}
			if err := json.Unmarshal(body, &fields); err != nil || !reflect.DeepEqual(fields, want) || r.URL.RawQuery != "" {
				t.Errorf("write request: %q, %v, query=%s", body, err, r.URL.RawQuery)
				http.Error(w, "unexpected write request", http.StatusBadRequest)
				return
			}
			if _, exists := files[targetPath]; !exists {
				t.Error("PUT attempted before file creation")
				http.Error(w, "missing target", http.StatusNotFound)
				return
			}
			files[targetPath] = fields["content"]
			switch mode {
			case unmatchedWritePartialFailure:
				runtime = runtimeState{InstalledMappings: []map[string]string{}, CleanupRequired: true}
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, partialErrorJSON)
				return
			case unmatchedWriteUnknown:
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Errorf("hijack after saving mapping: %v", err)
					return
				}
				if err := conn.Close(); err != nil {
					t.Errorf("close after saving mapping: %v", err)
				}
				return
			}
			json.NewEncoder(w).Encode(map[string]bool{"saved": true, "mappingUpdated": runtime.ActiveScenario != nil})
		case "GET " + apiPrefix + "/files/scenarios/content":
			wantQuery := url.Values{"path": {targetPath}}.Encode()
			content, exists := files[targetPath]
			if r.URL.RawQuery != wantQuery || !exists {
				t.Errorf("verification read: query=%s exists=%v", r.URL.RawQuery, exists)
				http.Error(w, "unexpected read", http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"content": content})
		default:
			t.Errorf("unexpected HTTP operation: %s %s", r.Method, r.URL)
			http.Error(w, "unexpected operation", http.StatusNotFound)
		}
	}))
	t.Cleanup(fixture.Close)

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
		before := snapshotRemote().trace
		result := call(name, args, false)
		if after := snapshotRemote().trace; !reflect.DeepEqual(before, after) {
			t.Fatalf("local tool %s contacted HTTP: %v -> %v", name, before, after)
		}
		return result
	}
	callHTTP := func(name string, args map[string]any, status int) map[string]any {
		t.Helper()
		envelope := call(name, args, false)
		if envelope["host"] != "qa" || envelope["httpStatus"] != float64(status) ||
			envelope["outcome"] != "success" || envelope["adapterError"] != nil {
			t.Fatalf("%s result: %v", name, envelope)
		}
		return envelope["data"].(map[string]any)
	}
	project := callLocal("project_create", map[string]any{"name": "Unmatched workflow"})["project"].(map[string]any)
	callLocal("host_add", map[string]any{"alias": "qa", "projectId": project["id"], "baseUrl": fixture.URL + apiPrefix})
	settings := callLocal("settings_update", map[string]any{"currentHost": "qa"})
	card := callLocal("index_put", map[string]any{"area": "scenarios", "path": existingPath,
		"kind": "file", "summary": "Контрольная карточка до работы с журналом."})["entry"]
	note := callLocal("knowledge_put", map[string]any{"area": "scenarios", "path": existingPath,
		"title": "Контрольная заметка", "body": "Сохранена до создания нового mapping.",
		"sources": []string{"host=qa; area=scenarios; path=" + existingPath}})["entry"]

	db, err := sql.Open("sqlite", filepath.Join(dataDir, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	var cardCount, noteCount int
	if err := db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM resource_index), (SELECT count(*) FROM knowledge)").
		Scan(&cardCount, &noteCount); err != nil || cardCount != 1 || noteCount != 1 {
		t.Fatalf("initial local records: %d/%d, %v", cardCount, noteCount, err)
	}
	// Снимок включает все поля и исходный JSON sources, в том числе идентификаторы и даты.
	snapshotLocal := func() [2]string {
		t.Helper()
		var result [2]string
		queries := []string{
			`SELECT json_group_array(json_object('host_id',host_id,'area',area,'path',path,'kind',kind,
                'summary',summary,'updated_at',updated_at,'last_seen_at',last_seen_at))
                FROM (SELECT * FROM resource_index ORDER BY host_id,area COLLATE BINARY,path COLLATE BINARY)`,
			`SELECT json_group_array(json_object('id',id,'project_id',project_id,'area',area,'path',path,
                'title',title,'body',body,'sources',sources,'updated_at',updated_at))
                FROM (SELECT * FROM knowledge ORDER BY id)`,
		}
		for i, query := range queries {
			if err := db.QueryRowContext(ctx, query).Scan(&result[i]); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	localBefore := snapshotLocal()
	checkLocal := func(stage string) {
		t.Helper()
		if after := snapshotLocal(); after != localBefore {
			t.Fatalf("%s changed local records/dates: %v -> %v", stage, localBefore, after)
		}
	}
	wantTrace := []string{
		"GET " + apiPrefix + "/requests?" + url.Values{"unmatched": {"true"}, "noScenario": {"true"}, "limit": {"1"}, "offset": {"0"}}.Encode(),
		"GET " + apiPrefix + "/requests/" + eventID,
		"POST " + apiPrefix + "/files/scenarios",
		"PUT " + apiPrefix + "/files/scenarios/content",
		"GET " + apiPrefix + "/files/scenarios/content?" + url.Values{"path": {targetPath}}.Encode(),
	}
	if mode != unmatchedWriteSuccess {
		wantTrace = wantTrace[:4]
	}
	checkRemote := func(stage string, wantFiles map[string]string, wantRequests []string, wantRuntime runtimeState) {
		t.Helper()
		got := snapshotRemote()
		if !reflect.DeepEqual(got.files, wantFiles) || !reflect.DeepEqual(got.journal, initialRemote.journal) ||
			!reflect.DeepEqual(got.directories, initialRemote.directories) || !reflect.DeepEqual(got.runtime, wantRuntime) {
			t.Fatalf("%s remote state: %+v, want files=%v runtime=%+v and unchanged journal/directories", stage, got, wantFiles, wantRuntime)
		}
		if !reflect.DeepEqual(got.trace, wantRequests) {
			t.Fatalf("%s HTTP trace: %v, want %v", stage, got.trace, wantRequests)
		}
	}
	checkRemote("initial", initialRemote.files, nil, initialRuntime)

	page := callHTTP("journal_list", map[string]any{"unmatched": true, "noScenario": true, "limit": 1, "offset": 0}, http.StatusOK)
	requests := page["requests"].([]any)
	if len(requests) != 1 || page["hasMore"] != false || page["total"] != float64(1) ||
		page["limit"] != float64(1) || page["offset"] != float64(0) || !reflect.DeepEqual(page["scenarios"], []any{}) {
		t.Fatalf("unexpected journal page: %v", page)
	}
	summary := requests[0].(map[string]any)
	journalID := summary["id"].(string)
	if journalID != eventID || journalID == mappingID || summary["matched"] != false ||
		summary["noScenario"] != true || summary["method"] != "GET" || summary["url"] != "/policy" {
		t.Fatalf("unexpected unmatched summary: %v", summary)
	}
	checkRemote("after journal_list", initialRemote.files, wantTrace[:1], initialRuntime)
	checkLocal("journal_list")

	detail := callHTTP("journal_get", map[string]any{"id": journalID}, http.StatusOK)
	var expectedDetail map[string]any
	if err := json.Unmarshal([]byte(detailJSON), &expectedDetail); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(detail, expectedDetail) {
		t.Fatalf("journal detail: %v, want %v", detail, expectedDetail)
	}
	var definition struct {
		ID      string
		Request struct{ Method, URL string }
	}
	if err := json.Unmarshal([]byte(mappingJSON), &definition); err != nil {
		t.Fatal(err)
	}
	request := detail["request"].(map[string]any)
	if definition.ID != mappingID || definition.ID == journalID ||
		definition.Request.Method != request["method"] || definition.Request.URL != request["url"] {
		t.Fatalf("prepared mapping does not describe the fixture request: %+v / %v", definition, request)
	}
	checkRemote("after journal_get", initialRemote.files, wantTrace[:2], initialRuntime)
	checkLocal("journal_get")

	created := callHTTP("object_create", map[string]any{"area": "scenarios", "path": targetPath, "type": "file"}, http.StatusCreated)
	if !reflect.DeepEqual(created, map[string]any{"path": targetPath, "type": "file"}) {
		t.Fatalf("create result: %v", created)
	}
	afterCreate := maps.Clone(initialRemote.files)
	afterCreate[targetPath] = ""
	checkRemote("after create", afterCreate, wantTrace[:3], initialRuntime)
	checkLocal("object_create")

	writeArgs := map[string]any{"path": targetPath, "content": mappingJSON}
	finalRuntime := initialRuntime
	switch mode {
	case unmatchedWritePartialFailure:
		envelope := call("scenario_file_write", writeArgs, true)
		var expectedData map[string]any
		if err := json.Unmarshal([]byte(partialErrorJSON), &expectedData); err != nil {
			t.Fatal(err)
		}
		// По действующему контракту отсутствие adapterError передаётся пропуском поля.
		expected := map[string]any{"host": "qa", "httpStatus": float64(500), "outcome": "error", "data": expectedData}
		if !reflect.DeepEqual(envelope, expected) {
			t.Fatalf("partial write response lost fields or changed outcome: %v, want %v", envelope, expected)
		}
		finalRuntime = runtimeState{InstalledMappings: []map[string]string{}, CleanupRequired: true}
	case unmatchedWriteUnknown:
		envelope := call("scenario_file_write", writeArgs, true)
		adapterError, ok := envelope["adapterError"].(map[string]any)
		if !ok || adapterError["code"] != "HTTP_TRANSPORT_ERROR" {
			t.Fatalf("unknown write transport error: %v", envelope)
		}
		message, ok := adapterError["message"].(string)
		if !ok || strings.TrimSpace(message) == "" {
			t.Fatalf("unknown write has no transport error message: %v", envelope)
		}
		expected := map[string]any{"host": "qa", "httpStatus": nil, "outcome": "unknown",
			"data": nil, "adapterError": adapterError}
		if !reflect.DeepEqual(envelope, expected) {
			t.Fatalf("unknown write invented status/data or changed fields: %v, want %v", envelope, expected)
		}
	case unmatchedWriteSuccess:
		saved := callHTTP("scenario_file_write", writeArgs, http.StatusOK)
		if !reflect.DeepEqual(saved, map[string]any{"saved": true, "mappingUpdated": false}) {
			t.Fatalf("save result: %v", saved)
		}
	}
	afterWrite := maps.Clone(afterCreate)
	afterWrite[targetPath] = mappingJSON
	checkRemote("after write", afterWrite, wantTrace[:4], finalRuntime)
	checkLocal("scenario_file_write")

	if mode == unmatchedWriteSuccess {
		read := callHTTP("file_read", map[string]any{"area": "scenarios", "path": targetPath}, http.StatusOK)
		if !reflect.DeepEqual(read, map[string]any{"content": mappingJSON}) {
			t.Fatalf("verification content: %v", read)
		}
		checkRemote("after explicit read", afterWrite, wantTrace, finalRuntime)
		checkLocal("file_read")
	}

	index := callLocal("index_find", nil)
	knowledge := callLocal("knowledge_find", nil)
	if !reflect.DeepEqual(index["entries"], []any{card}) || !reflect.DeepEqual(knowledge["entries"], []any{note}) ||
		index["hasMore"] != false || knowledge["hasMore"] != false {
		t.Fatalf("control records changed through MCP: index=%v knowledge=%v", index, knowledge)
	}
	missing := callLocal("index_find", map[string]any{"area": "scenarios", "pathPrefix": targetPath})
	if len(missing["entries"].([]any)) != 0 || missing["hasMore"] != false {
		t.Fatalf("new file automatically indexed: %v", missing)
	}
	if after := callLocal("settings_get", nil); !reflect.DeepEqual(after, settings) {
		t.Fatalf("workflow changed settings: %v -> %v", settings, after)
	}
	closeSession()
	checkLocal("after process exit")
	checkRemote("after process exit", afterWrite, wantTrace, finalRuntime)
}
