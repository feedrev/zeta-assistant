package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zeta-assistant/internal/localdb"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestStdioIntegration проверяет настоящий исполняемый файл.
// Готовая сборка позволяет запускать тест под Windows без установленного Go.
// При её отсутствии сборка всегда выполняется без доступа к сети.
func TestStdioIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	binary := stdioTestBinary(t, ctx)
	dataDir := t.TempDir()
	t.Setenv("ZCODE_PLUGIN_DATA", dataDir)
	var requests atomic.Int64
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("unexpected mutation in read-only stdio fixture: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Accept") != "application/json" || r.Header.Get("Content-Type") != "" || r.Header.Get("X-Zeta-Request") != "" {
			t.Errorf("read headers: %v", r.Header)
		}
		for name := range r.Header {
			if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
				t.Errorf("unexpected browser header: %s", name)
			}
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 {
			t.Errorf("unexpected request body: %q, %v", body, err)
		}
		endpoint := ""
		for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api"} {
			if strings.HasPrefix(r.URL.Path, prefix+"/") {
				endpoint = strings.TrimPrefix(r.URL.Path, prefix)
				break
			}
		}
		reply := ""
		query := url.Values{}
		switch endpoint {
		case "/scenarios":
			reply = `{"scenarios":["demo"],"activeScenario":null,"installedMappings":[],"cleanupRequired":false}`
		case "/files/scenarios", "/files/responses":
			reply = `{"entries":[]}`
		case "/files/scenarios/content":
			query.Set("path", "demo/mappings/a.json")
			reply = `{"content":"scenario text"}`
		case "/files/responses/content":
			query.Set("path", "shared/ответ %2F + & #.txt")
			reply = `{"content":"response text"}`
		case "/requests":
			query.Set("unmatched", "true")
			query.Set("limit", "1")
			query.Set("offset", "0")
			reply = `{"requests":[],"hasMore":false,"total":0,"limit":1,"offset":0,"scenarios":[]}`
		case "/requests/22222222-2222-4222-8222-222222222222":
			reply = `{"id":"22222222-2222-4222-8222-222222222222","timestamp":"2026-10-25T10:00:00Z","noScenario":true,"matched":false,"request":{"timestamp":"2026-10-25T10:00:00Z","headers":{}},"response":{}}`
		default:
			t.Errorf("unexpected endpoint: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.RawQuery != query.Encode() {
			t.Errorf("query changed: %s, want %s", r.URL.RawQuery, query.Encode())
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, reply)
	}))
	defer fixture.Close()

	session, closeSession := startStdioSession(t, ctx, binary, dataDir)
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	expectedNames := []string{
		"projects_list", "project_create", "project_rename", "index_find", "index_put", "index_remove",
		"knowledge_find", "knowledge_put", "knowledge_remove",
		"ping", "host_add", "hosts_list", "host_rename",
		"settings_get", "settings_update", "host_set_project", "host_update_url", "host_remove",
		"scenarios_list", "scenario_activate", "scenario_stop",
		"scenario_files_tree", "response_files_tree", "file_read",
		"response_file_write", "scenario_file_write",
		"object_create", "object_rename", "object_delete",
		"journal_clear", "journal_list", "journal_get",
	}
	if len(listed.Tools) != len(expectedNames) {
		t.Fatalf("ListTools count=%d, want %d", len(listed.Tools), len(expectedNames))
	}
	inputs := map[string]*jsonschema.Resolved{}
	outputs := map[string]*jsonschema.Resolved{}
	for _, tool := range listed.Tools {
		if inputs[tool.Name] != nil {
			t.Fatalf("duplicate tool %s", tool.Name)
		}
		inputs[tool.Name] = resolveStdioSchema(t, tool.InputSchema)
		outputs[tool.Name] = resolveStdioSchema(t, tool.OutputSchema)
	}
	for _, name := range expectedNames {
		if inputs[name] == nil || outputs[name] == nil {
			t.Fatalf("missing expected tool %s", name)
		}
	}
	call := stdioToolCaller(t, ctx, session, inputs, outputs)
	if ping := call("ping", nil, false); ping["status"] != "ok" {
		t.Fatalf("ping: %v", ping)
	}
	if hosts := call("hosts_list", nil, false)["hosts"].([]any); len(hosts) != 0 {
		t.Fatalf("fresh SQLite unexpectedly populated: %v", hosts)
	}
	initial := call("settings_get", nil, false)
	if initial["currentHost"] != nil || initial["username"] != nil {
		t.Fatalf("fresh settings: %v", initial)
	}
	emptyProjects := call("projects_list", nil, false)
	if len(emptyProjects["projects"].([]any)) != 0 {
		t.Fatalf("fresh projects: %v", emptyProjects)
	}
	project := call("project_create", map[string]any{"name": "stdio project"}, false)["project"].(map[string]any)
	projectID := project["id"]
	call("project_rename", map[string]any{"projectId": projectID, "newName": "проект"}, false)
	first := call("host_add", map[string]any{"projectId": projectID, "alias": "regression", "baseUrl": fixture.URL + "/__zeta/api"}, false)["host"].(map[string]any)
	alternate := call("host_add", map[string]any{"projectId": projectID, "alias": "regression-alt", "baseUrl": fixture.URL + "/__admin/zeta/api"}, false)["host"].(map[string]any)
	call("settings_update", map[string]any{"username": "регрессия", "currentHost": "regression"}, false)
	renamed := call("host_rename", map[string]any{"alias": "regression", "newAlias": "регрессия-current"}, false)["host"].(map[string]any)
	if renamed["id"] != first["id"] || renamed["current"] != true {
		t.Fatalf("rename lost ID/current: %v", renamed)
	}
	hosts := call("hosts_list", nil, false)["hosts"].([]any)
	if len(hosts) != 2 || hosts[0].(map[string]any)["alias"] != "регрессия-current" {
		t.Fatalf("registered hosts: %v", hosts)
	}
	groups := call("projects_list", nil, false)
	if len(groups["projects"].([]any)) != 1 {
		t.Fatalf("project grouping: %v", groups)
	}
	if first["projectId"] != projectID || first["projectName"] != "проект" || renamed["projectId"] != projectID {
		t.Fatalf("host project metadata: %v / %v", first, renamed)
	}
	otherProject := call("project_create", map[string]any{"name": "second project"}, false)["project"].(map[string]any)
	for _, id := range []any{projectID, otherProject["id"], otherProject["id"]} {
		assigned := call("host_set_project", map[string]any{"alias": "регрессия-current", "projectId": id}, false)["host"].(map[string]any)
		if assigned["id"] != first["id"] || assigned["alias"] != renamed["alias"] || assigned["baseUrl"] != first["baseUrl"] || assigned["current"] != true || assigned["projectId"] != id {
			t.Fatalf("set project changed host identity/selection: %v", assigned)
		}
	}
	currentProject := call("settings_get", nil, false)["currentHost"].(map[string]any)
	if currentProject["id"] != first["id"] || currentProject["projectId"] != otherProject["id"] {
		t.Fatalf("set project settings: %v", currentProject)
	}
	groups = call("projects_list", nil, false)
	if len(groups["projects"].([]any)) != 2 {
		t.Fatalf("updated project groups: %v", groups)
	}
	putArgs := map[string]any{"area": "responses", "path": "shared/ответ.txt", "kind": "file", "summary": "stdio hint"}
	saved := call("index_put", putArgs, false)
	if saved["host"].(map[string]any)["id"] != first["id"] || saved["entry"].(map[string]any)["summary"] != "stdio hint" || saved["entry"].(map[string]any)["lastSeenAt"] != nil {
		t.Fatalf("index_put saved: %v", saved)
	}
	delete(putArgs, "summary")
	repeated := call("index_put", putArgs, false)
	if !reflect.DeepEqual(saved, repeated) {
		t.Fatalf("omitted summary changed card: %v / %v", saved, repeated)
	}
	putArgs["summary"] = nil
	cleared := call("index_put", putArgs, false)
	if cleared["entry"].(map[string]any)["summary"] != nil {
		t.Fatalf("summary not cleared: %v", cleared)
	}
	putArgs["summary"] = "stdio hint"
	call("index_put", putArgs, false)
	explicitPut := call("index_put", map[string]any{"host": "regression-alt", "area": "responses", "path": "other/hint.txt", "kind": "file"}, false)
	if explicitPut["host"].(map[string]any)["alias"] != "regression-alt" || explicitPut["entry"].(map[string]any)["summary"] != nil {
		t.Fatalf("explicit put: %v", explicitPut)
	}
	for _, args := range []map[string]any{
		{"area": "responses", "path": "bad", "kind": "mapping"},
		{"host": "missing", "area": "responses", "path": "bad", "kind": "file"},
		{"area": "responses", "path": "bad", "kind": "file", "updatedAt": "2026-11-04T10:00:00.000Z"},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "index_put", Arguments: args})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("index_put local error: %+v %v", result, err)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok || strings.TrimSpace(text.Text) == "" {
			t.Fatalf("missing put error text: %+v", result)
		}
	}
	for _, args := range []map[string]any{nil, {"host": "regression-alt", "area": "responses", "pathPrefix": "shared/", "limit": 1, "offset": 0}} {
		page := call("index_find", args, false)
		host := page["host"].(map[string]any)
		wantAlias := "регрессия-current"
		if args != nil {
			wantAlias = "regression-alt"
		}
		wantCount := 1
		if args != nil {
			wantCount = 0
		}
		if host["alias"] != wantAlias || len(page["entries"].([]any)) != wantCount || page["hasMore"] != false {
			t.Fatalf("local index page: %v", page)
		}
	}
	for _, q := range []string{"STDIO HINT", "ОТВЕТ"} {
		page := call("index_find", map[string]any{"q": q}, false)
		entries := page["entries"].([]any)
		if len(entries) != 1 || page["hasMore"] != false ||
			entries[0].(map[string]any)["path"] != "shared/ответ.txt" ||
			entries[0].(map[string]any)["summary"] != "stdio hint" {
			t.Fatalf("stdio lowercase index query %q: %v", q, page)
		}
	}
	for _, wantRemoved := range []bool{true, false} {
		removed := call("index_remove", map[string]any{"area": "responses", "path": "shared/ответ.txt"}, false)
		if removed["removed"] != wantRemoved || removed["host"].(map[string]any)["id"] != first["id"] {
			t.Fatalf("index_remove: %v", removed)
		}
	}
	emptyIndex := call("index_find", nil, false)
	if len(emptyIndex["entries"].([]any)) != 0 || emptyIndex["hasMore"] != false {
		t.Fatalf("index_remove did not remove card: %v", emptyIndex)
	}
	otherIndex := call("index_find", map[string]any{"host": "regression-alt"}, false)
	if len(otherIndex["entries"].([]any)) != 1 {
		t.Fatalf("index_remove touched another host: %v", otherIndex)
	}
	explicitRemove := call("index_remove", map[string]any{"host": "regression-alt", "area": "responses", "path": "other/hint.txt"}, false)
	if explicitRemove["removed"] != true || explicitRemove["host"].(map[string]any)["alias"] != "regression-alt" {
		t.Fatalf("explicit removal: %v", explicitRemove)
	}
	emptyOther := call("index_find", map[string]any{"host": "regression-alt"}, false)
	if len(emptyOther["entries"].([]any)) != 0 {
		t.Fatalf("explicit remove failed: %v", emptyOther)
	}
	for _, args := range []map[string]any{
		{"area": "responses", "pathPrefix": "shared/"},
		{"host": "missing", "area": "responses", "path": "shared/ответ.txt"},
		{"area": "responses", "path": "shared/ответ.txt", "kind": "file"},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "index_remove", Arguments: args})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("index_remove local error: %+v %v", result, err)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok || strings.TrimSpace(text.Text) == "" {
			t.Fatalf("missing remove error text: %+v", result)
		}
	}
	for _, args := range []map[string]any{{"host": "missing"}, {"pathPrefix": "shared/"}, {"extra": true}} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "index_find", Arguments: args})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("index_find local error: %+v %v", result, err)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok || strings.TrimSpace(text.Text) == "" {
			t.Fatalf("missing local error text: %+v", result)
		}
	}
	// Готовые записи знаний проверяют поиск независимо от адаптера записи.
	knowledgeDB, err := sql.Open("sqlite", filepath.Join(dataDir, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer knowledgeDB.Close()
	owner := int64(otherProject["id"].(float64))
	original := int64(projectID.(float64))
	call("host_add", map[string]any{"projectId": owner, "alias": "knowledge-peer", "baseUrl": fixture.URL + "/__zeta/api"}, false)
	var notes []localdb.KnowledgeEntry
	for _, input := range []localdb.KnowledgePut{
		{Title: "Project note", Body: "Shared body", Sources: []string{"host=old; historical source"}},
		{Area: new("responses"), Title: "Area note", Body: "Area body", Sources: []string{"source"}},
		{Area: new("responses"), Path: new("demo/A%_\\Ж"), Title: "Resource note", Body: "Счёт", Sources: []string{"quoted \"value\"\n", "same", "same"}},
	} {
		entry, err := localdb.PutKnowledge(ctx, knowledgeDB, owner, input)
		if err != nil {
			t.Fatal(err)
		}
		notes = append(notes, entry)
	}
	foreign, err := localdb.PutKnowledge(ctx, knowledgeDB, original, localdb.KnowledgePut{Title: "Foreign note", Body: "Foreign body", Sources: []string{"foreign source"}})
	if err != nil {
		t.Fatal(err)
	}
	const largeKnowledgeID = int64(9007199254740993)
	if _, err := knowledgeDB.ExecContext(ctx, "UPDATE knowledge SET id=? WHERE id=?", largeKnowledgeID, notes[2].ID); err != nil {
		t.Fatal(err)
	}
	notes[2].ID = largeKnowledgeID
	for _, tc := range []struct {
		args  map[string]any
		count int
		alias string
		more  bool
	}{
		{nil, 3, "регрессия-current", false},
		{map[string]any{"host": "knowledge-peer"}, 3, "knowledge-peer", false},
		{map[string]any{"host": "regression-alt"}, 1, "regression-alt", false},
		{map[string]any{"area": nil}, 1, "регрессия-current", false},
		{map[string]any{"area": "responses"}, 2, "регрессия-current", false},
		{map[string]any{"area": "responses", "pathPrefix": "demo/", "q": "сЧЁТ", "id": largeKnowledgeID, "limit": 1, "offset": 0}, 1, "регрессия-current", false},
		{map[string]any{"limit": 1, "offset": 1}, 1, "регрессия-current", true},
		{map[string]any{"id": foreign.ID}, 0, "регрессия-current", false},
		{map[string]any{"q": "SHARED BODY"}, 1, "регрессия-current", false},
		{map[string]any{"q": "\"VALUE\"\n"}, 1, "регрессия-current", false},
		{map[string]any{"q": "missing"}, 0, "регрессия-current", false},
	} {
		page := call("knowledge_find", tc.args, false)
		if page["host"].(map[string]any)["alias"] != tc.alias || len(page["entries"].([]any)) != tc.count || page["hasMore"] != tc.more {
			t.Fatalf("stdio knowledge context/filters: %v", page)
		}
	}
	// Декодируем текст напрямую: SDK округляет числа больше 2^53 при разборе в map.
	for _, args := range []map[string]any{
		{"id": largeKnowledgeID},
		{"offset": largeKnowledgeID},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "knowledge_find", Arguments: args})
		if err != nil || result == nil || result.IsError || result.StructuredContent == nil || len(result.Content) != 1 {
			t.Fatalf("stdio exact knowledge call: %+v %v", result, err)
		}
		var page struct {
			Entries []localdb.KnowledgeEntry
			Offset  int64
		}
		if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &page); err != nil {
			t.Fatal(err)
		}
		if args["id"] != nil && (len(page.Entries) != 1 || !reflect.DeepEqual(page.Entries[0], notes[2])) {
			t.Fatalf("stdio knowledge ID/content rounded: %+v", page)
		}
		if args["offset"] != nil && (page.Offset != largeKnowledgeID || len(page.Entries) != 0) {
			t.Fatalf("stdio knowledge offset rounded: %+v", page)
		}
	}
	for _, args := range []map[string]any{{"host": "missing"}, {"area": nil, "pathPrefix": "demo/"}, {"id": 0}, {"projectId": owner}} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "knowledge_find", Arguments: args})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("stdio knowledge local error: %+v %v", result, err)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok || strings.TrimSpace(text.Text) == "" {
			t.Fatal("missing knowledge error text")
		}
	}
	persisted, err := localdb.FindKnowledge(ctx, knowledgeDB, owner, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(persisted.Entries, notes) {
		t.Fatalf("stdio search changed knowledge: %+v %v", persisted, err)
	}

	type knowledgePutWire struct {
		Host struct {
			ID, ProjectID int64
			Alias         string
		}
		Entry localdb.KnowledgeEntry
	}
	putKnowledgeStdio := func(args map[string]any) knowledgePutWire {
		t.Helper()
		if err := inputs["knowledge_put"].Validate(args); err != nil {
			t.Fatalf("put input schema: %v", err)
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "knowledge_put", Arguments: args})
		if err != nil || result == nil || result.IsError || result.StructuredContent == nil || len(result.Content) != 1 {
			t.Fatalf("stdio put: %+v %v", result, err)
		}
		if err := outputs["knowledge_put"].Validate(result.StructuredContent); err != nil {
			t.Fatalf("put output schema: %v", err)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatal("missing put fallback")
		}
		var fallback any
		if err := json.Unmarshal([]byte(text.Text), &fallback); err != nil || !reflect.DeepEqual(result.StructuredContent, fallback) {
			t.Fatal("put fallback differs from structured content")
		}
		var output knowledgePutWire
		if err := json.Unmarshal([]byte(text.Text), &output); err != nil {
			t.Fatal(err)
		}
		return output
	}
	putKnowledgeArgs := map[string]any{"host": "knowledge-peer", "title": " New title ", "body": " Body\n", "sources": []string{" historical source ", "same", "same"}, "area": "responses", "path": "folder/A%_\\Ж"}
	putCreated := putKnowledgeStdio(putKnowledgeArgs)
	if putCreated.Host.Alias != "knowledge-peer" || putCreated.Host.ProjectID != owner || putCreated.Entry.ID <= largeKnowledgeID ||
		putCreated.Entry.Title != putKnowledgeArgs["title"] || !reflect.DeepEqual(putCreated.Entry.Sources, putKnowledgeArgs["sources"]) {
		t.Fatalf("stdio creation: %+v", putCreated)
	}
	savedPage := call("knowledge_find", map[string]any{"id": putCreated.Entry.ID}, false)
	if len(savedPage["entries"].([]any)) != 1 {
		t.Fatal("stdio put was not found")
	}
	const oldKnowledgeDate = "2000-01-01T00:00:00.000Z"
	if _, err := knowledgeDB.ExecContext(ctx, "UPDATE knowledge SET updated_at=? WHERE id=?", oldKnowledgeDate, largeKnowledgeID); err != nil {
		t.Fatal(err)
	}
	replaceArgs := map[string]any{"id": largeKnowledgeID, "title": notes[2].Title, "body": notes[2].Body,
		"sources": notes[2].Sources, "area": *notes[2].Area, "path": *notes[2].Path}
	identicalPut := putKnowledgeStdio(replaceArgs)
	if identicalPut.Entry.ID != largeKnowledgeID || identicalPut.Entry.UpdatedAt != oldKnowledgeDate ||
		identicalPut.Host.Alias != "регрессия-current" {
		t.Fatalf("stdio identical replacement: %+v", identicalPut)
	}
	replaceArgs["host"] = "knowledge-peer"
	replaceArgs["body"] = "Updated through peer"
	delete(replaceArgs, "area")
	delete(replaceArgs, "path")
	replacedPut := putKnowledgeStdio(replaceArgs)
	if replacedPut.Entry.ID != largeKnowledgeID || replacedPut.Entry.Body != "Updated through peer" || replacedPut.Entry.Area != nil ||
		replacedPut.Entry.Path != nil || replacedPut.Entry.UpdatedAt == oldKnowledgeDate || !reflect.DeepEqual(replacedPut.Entry.Sources, notes[2].Sources) {
		t.Fatalf("stdio full replacement: %+v", replacedPut)
	}
	repeatedPut := putKnowledgeStdio(replaceArgs)
	if !reflect.DeepEqual(repeatedPut.Entry, replacedPut.Entry) {
		t.Fatal("stdio identical replacement advanced date")
	}
	beforePutErrors, err := localdb.FindKnowledge(ctx, knowledgeDB, owner, localdb.KnowledgeFindOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, overrides := range []map[string]any{
		{"host": "regression-alt", "id": largeKnowledgeID},
		{"id": json.Number("9223372036854775807")}, {"id": nil}, {"sources": []any{1}},
	} {
		args := map[string]any{"title": "Rejected", "body": "Body", "sources": []string{"source"}}
		for key, value := range overrides {
			args[key] = value
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "knowledge_put", Arguments: args})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("stdio put local error: %+v %v", result, err)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok || strings.TrimSpace(text.Text) == "" {
			t.Fatal("missing put error text")
		}
		if _, ok := overrides["sources"]; !ok && overrides["id"] != nil && !strings.Contains(text.Text, "knowledge not found:") {
			t.Fatalf("missing/foreign put error: %s", text.Text)
		}
	}
	afterPutErrors, err := localdb.FindKnowledge(ctx, knowledgeDB, owner, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(beforePutErrors, afterPutErrors) {
		t.Fatal("stdio put error changed knowledge")
	}
	foreignAfterPut, err := localdb.FindKnowledge(ctx, knowledgeDB, original, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(foreignAfterPut.Entries, []localdb.KnowledgeEntry{foreign}) {
		t.Fatal("stdio put changed foreign knowledge")
	}
	if page := call("index_find", nil, false); len(page["entries"].([]any)) != 0 {
		t.Fatal("knowledge put changed the index")
	}

	foreignRemove := call("knowledge_remove", map[string]any{"host": "regression-alt", "id": putCreated.Entry.ID}, false)
	if foreignRemove["removed"] != false || foreignRemove["host"].(map[string]any)["alias"] != "regression-alt" {
		t.Fatalf("stdio foreign removal: %v", foreignRemove)
	}
	// Нечётный ID больше 2^53 нельзя округлять перед удалением.
	for _, want := range []bool{true, false} {
		removed := call("knowledge_remove", map[string]any{"host": "knowledge-peer", "id": largeKnowledgeID}, false)
		if removed["removed"] != want || removed["host"].(map[string]any)["alias"] != "knowledge-peer" ||
			removed["host"].(map[string]any)["projectId"] != float64(owner) {
			t.Fatalf("stdio exact peer removal: %v", removed)
		}
	}
	for _, want := range []bool{true, false} {
		removed := call("knowledge_remove", map[string]any{"id": putCreated.Entry.ID}, false)
		if removed["removed"] != want || removed["host"].(map[string]any)["alias"] != "регрессия-current" {
			t.Fatalf("stdio current removal: %v", removed)
		}
	}
	for _, id := range []int64{largeKnowledgeID, putCreated.Entry.ID} {
		page := call("knowledge_find", map[string]any{"id": id}, false)
		if len(page["entries"].([]any)) != 0 || page["hasMore"] != false {
			t.Fatalf("stdio remove/find: %v", page)
		}
	}
	if unknown := call("knowledge_remove", map[string]any{"id": int64(9223372036854775807)}, false); unknown["removed"] != false {
		t.Fatalf("stdio unknown ID: %v", unknown)
	}
	for _, args := range []map[string]any{
		{}, {"id": nil}, {"id": 0}, {"id": 1.5}, {"id": json.Number("1.00000000000000000000001")},
		{"id": 1, "q": "all"}, {"host": "missing", "id": 1},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "knowledge_remove", Arguments: args})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("stdio remove local error: %+v %v", result, err)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok || strings.TrimSpace(text.Text) == "" {
			t.Fatal("missing remove error text")
		}
	}
	remainingKnowledge, err := localdb.FindKnowledge(ctx, knowledgeDB, owner, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(remainingKnowledge.Entries, notes[:2]) {
		t.Fatalf("stdio removal changed other notes: %+v %v", remainingKnowledge, err)
	}
	remainingForeign, err := localdb.FindKnowledge(ctx, knowledgeDB, original, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(remainingForeign.Entries, []localdb.KnowledgeEntry{foreign}) {
		t.Fatal("stdio removal changed foreign knowledge")
	}
	if page := call("index_find", nil, false); len(page["entries"].([]any)) != 0 {
		t.Fatal("knowledge removal changed the index")
	}

	if requests.Load() != 0 {
		t.Fatal("local MCP operations contacted HTTP")
	}
	reads := []struct {
		name string
		args map[string]any
	}{
		{"scenarios_list", nil},
		{"scenario_files_tree", nil},
		{"response_files_tree", nil},
		{"file_read", map[string]any{"area": "scenarios", "path": "demo/mappings/a.json"}},
		{"file_read", map[string]any{"area": "responses", "path": "shared/ответ %2F + & #.txt"}},
		{"journal_list", map[string]any{"unmatched": true, "limit": 1, "offset": 0}},
		{"journal_get", map[string]any{"id": "22222222-2222-4222-8222-222222222222"}},
	}
	for _, alias := range []string{"", "regression-alt"} {
		wantAlias := alias
		if alias == "" {
			wantAlias = "регрессия-current"
		}
		for _, read := range reads {
			args := map[string]any{}
			for key, value := range read.args {
				args[key] = value
			}
			if alias != "" {
				args["host"] = alias
			}
			before := requests.Load()
			envelope := call(read.name, args, false)
			if envelope["host"] != wantAlias || envelope["httpStatus"] != float64(200) || envelope["outcome"] != "success" || envelope["adapterError"] != nil || requests.Load() != before+1 {
				t.Fatalf("%s envelope/request count: %v", read.name, envelope)
			}
		}
	}
	// Мутации проверяются только на ошибках локальной валидации.
	// Изменяющие HTTP-запросы не отправляются даже тестовому серверу.
	for _, name := range []string{
		"response_file_write", "scenario_file_write",
		"object_create", "object_rename", "object_delete",
		"scenario_activate", "scenario_stop", "journal_clear",
	} {
		envelope := call(name, map[string]any{"unexpected": true}, true)
		adapter := envelope["adapterError"].(map[string]any)
		if envelope["host"] != nil || envelope["httpStatus"] != nil || envelope["outcome"] != "error" || envelope["data"] != nil || adapter["code"] != "INVALID_ARGUMENT" {
			t.Fatalf("%s local error: %v", name, envelope)
		}
	}
	if requests.Load() != 14 {
		t.Fatalf("extra HTTP requests: %d, want 14", requests.Load())
	}
	current := call("settings_get", nil, false)
	if current["username"] != "регрессия" || current["currentHost"].(map[string]any)["alias"] != "регрессия-current" {
		t.Fatalf("explicit host changed global settings: %v", current)
	}
	// Меняем выбранную и невыбранную регистрации после HTTP-проверок,
	// чтобы последующие запросы случайно не ушли на новый URL.
	var urlCards []localdb.IndexEntry
	for _, id := range []int64{int64(first["id"].(float64)), int64(alternate["id"].(float64))} {
		card, err := localdb.PutIndex(ctx, knowledgeDB, id, localdb.IndexPut{Area: "responses", Path: "url-preserved", Kind: "file", SummarySet: true, Summary: new("hint")})
		if err != nil {
			t.Fatal(err)
		}
		urlCards = append(urlCards, card)
	}
	changedURL := fixture.URL + "/changed/%61/__zeta/api/"
	for _, alias := range []string{"регрессия-current", "regression-alt", "регрессия-current"} {
		updated := call("host_update_url", map[string]any{"alias": alias, "baseUrl": changedURL}, false)
		host := updated["host"].(map[string]any)
		expectedID, expectedProject := first["id"], otherProject["id"]
		if alias == "regression-alt" {
			expectedID = alternate["id"]
			expectedProject = projectID
		}
		if len(host) != 5 || host["id"] != expectedID || host["alias"] != alias || host["baseUrl"] != changedURL || host["projectId"] != expectedProject {
			t.Fatalf("stdio URL update: %v", updated)
		}
	}
	const largeURLProjectID = int64(9007199254740993)
	const largeURLHostID = int64(9223372036854775807)
	if _, err := knowledgeDB.ExecContext(ctx, "INSERT INTO projects(id,name) VALUES(?,?)", largeURLProjectID, "Large URL"); err != nil {
		t.Fatal(err)
	}
	if _, err := knowledgeDB.ExecContext(ctx, "INSERT INTO hosts(id,project_id,alias,base_url) VALUES(?,?,?,?)", largeURLHostID, largeURLProjectID, "large-url", fixture.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	precise, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "host_update_url", Arguments: map[string]any{"alias": "large-url", "baseUrl": changedURL}})
	if err != nil || precise == nil || precise.IsError || precise.StructuredContent == nil || len(precise.Content) != 1 {
		t.Fatalf("stdio exact URL update: %+v %v", precise, err)
	}
	if err := outputs["host_update_url"].Validate(precise.StructuredContent); err != nil {
		t.Fatal(err)
	}
	var exactURL struct{ Host localdb.HostContext }
	if err := json.Unmarshal([]byte(precise.Content[0].(*mcp.TextContent).Text), &exactURL); err != nil {
		t.Fatal(err)
	}
	if exactURL.Host.ID != largeURLHostID || exactURL.Host.ProjectID != largeURLProjectID || exactURL.Host.BaseURL != changedURL {
		t.Fatalf("stdio URL IDs rounded: %+v", exactURL)
	}
	for _, args := range []map[string]any{
		{"baseUrl": changedURL}, {"alias": "missing", "baseUrl": changedURL}, {"alias": "регрессия-current", "baseUrl": nil},
		{"alias": "регрессия-current", "baseUrl": changedURL, "host": "regression-alt"},
		{"alias": "регрессия-current", "baseUrl": changedURL + "?"},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "host_update_url", Arguments: args})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("stdio URL local error: %+v %v", result, err)
		}
	}
	afterURLSettings := call("settings_get", nil, false)
	expectedURLSettings := map[string]any{}
	for key, value := range current {
		expectedURLSettings[key] = value
	}
	expectedCurrent := map[string]any{}
	for key, value := range current["currentHost"].(map[string]any) {
		expectedCurrent[key] = value
	}
	expectedCurrent["baseUrl"] = changedURL
	expectedURLSettings["currentHost"] = expectedCurrent
	if !reflect.DeepEqual(afterURLSettings, expectedURLSettings) {
		t.Fatalf("URL update changed selection/profile: %v", afterURLSettings)
	}
	for i, id := range []int64{int64(first["id"].(float64)), int64(alternate["id"].(float64))} {
		page, err := localdb.FindIndex(ctx, knowledgeDB, id, localdb.IndexFindOptions{})
		if err != nil || !reflect.DeepEqual(page.Entries, []localdb.IndexEntry{urlCards[i]}) {
			t.Fatalf("stdio URL update changed index: %+v %v", page, err)
		}
	}
	urlKnowledge, err := localdb.FindKnowledge(ctx, knowledgeDB, owner, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(urlKnowledge.Entries, remainingKnowledge.Entries) {
		t.Fatal("stdio URL update changed project knowledge/sources")
	}
	urlForeign, err := localdb.FindKnowledge(ctx, knowledgeDB, original, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(urlForeign.Entries, remainingForeign.Entries) {
		t.Fatal("stdio URL update changed other knowledge")
	}
	if requests.Load() != 14 {
		t.Fatalf("URL update caused HTTP requests: %d", requests.Load())
	}

	cleanHostRemoval := call("host_remove", map[string]any{"alias": "knowledge-peer"}, false)
	if !reflect.DeepEqual(cleanHostRemoval, map[string]any{"removedHosts": float64(1), "removedIndexEntries": float64(0), "currentHostCleared": false}) {
		t.Fatalf("stdio ordinary host removal: %v", cleanHostRemoval)
	}
	for _, tc := range []struct{ alias, message string }{
		{"регрессия-current", "host is current:"},
		{"regression-alt", "host has resource index entries:"},
		{"knowledge-peer", "host not found:"},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "host_remove", Arguments: map[string]any{"alias": tc.alias}})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("stdio host removal guard: %+v %v", result, err)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok || !strings.Contains(text.Text, tc.message) {
			t.Fatalf("wrong host removal guard/priority: %+v", result)
		}
	}
	removedCurrent := call("host_remove", map[string]any{"alias": "регрессия-current", "purgeLocal": true}, false)
	if !reflect.DeepEqual(removedCurrent, map[string]any{"removedHosts": float64(1), "removedIndexEntries": float64(1), "currentHostCleared": true}) {
		t.Fatalf("stdio current host purge: %v", removedCurrent)
	}
	afterCurrentRemoval := call("settings_get", nil, false)
	if afterCurrentRemoval["currentHost"] != nil || afterCurrentRemoval["username"] != "регрессия" {
		t.Fatalf("host purge changed profile or chose fallback: %v", afterCurrentRemoval)
	}
	removedOther := call("host_remove", map[string]any{"alias": "regression-alt", "purgeLocal": true}, false)
	if !reflect.DeepEqual(removedOther, map[string]any{"removedHosts": float64(1), "removedIndexEntries": float64(1), "currentHostCleared": false}) {
		t.Fatalf("stdio other host purge: %v", removedOther)
	}
	for _, args := range []map[string]any{{}, {"alias": nil}, {"alias": "large-url", "purgeLocal": nil}, {"alias": "large-url", "extra": true}, {"alias": "regression-alt", "purgeLocal": true}} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "host_remove", Arguments: args})
		if err != nil || result == nil || !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
			t.Fatalf("stdio host removal local error: %+v %v", result, err)
		}
	}
	remainingURLHosts, err := localdb.ListHosts(ctx, knowledgeDB)
	if err != nil || len(remainingURLHosts) != 1 || remainingURLHosts[0].ID != largeURLHostID || remainingURLHosts[0].ProjectID != largeURLProjectID ||
		remainingURLHosts[0].Alias != "large-url" || remainingURLHosts[0].BaseURL != changedURL || remainingURLHosts[0].Current {
		t.Fatalf("stdio removal changed other registration: %+v %v", remainingURLHosts, err)
	}
	afterHostRemovalKnowledge, err := localdb.FindKnowledge(ctx, knowledgeDB, owner, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(afterHostRemovalKnowledge.Entries, remainingKnowledge.Entries) {
		t.Fatal("last-host removal changed shared knowledge/sources")
	}
	afterHostRemovalForeign, err := localdb.FindKnowledge(ctx, knowledgeDB, original, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(afterHostRemovalForeign.Entries, remainingForeign.Entries) {
		t.Fatal("last-host removal changed other project knowledge")
	}
	var keptProjects, remainingCards int
	if err := knowledgeDB.QueryRowContext(ctx, "SELECT count(*) FROM projects WHERE id IN (?,?)", owner, original).Scan(&keptProjects); err != nil || keptProjects != 2 {
		t.Fatal("stdio last-host removal deleted a project")
	}
	if err := knowledgeDB.QueryRowContext(ctx, "SELECT count(*) FROM resource_index").Scan(&remainingCards); err != nil || remainingCards != 0 {
		t.Fatal("stdio purge index counters/scope mismatch")
	}
	if requests.Load() != 14 {
		t.Fatalf("host removal caused HTTP requests: %d", requests.Load())
	}

	closeSession()
	dbPath := filepath.Join(dataDir, "state.sqlite3")
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	var tables, username string
	var alias sql.NullString
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT group_concat(name, ',') FROM (SELECT name FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name)`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT s.username, h.alias FROM settings s LEFT JOIN hosts h ON h.id=s.current_host_id WHERE s.id=1").Scan(&username, &alias); err != nil {
		t.Fatal(err)
	}
	if version != 1 || tables != "hosts,knowledge,projects,resource_index,settings" || username != "регрессия" || alias.Valid {
		t.Fatalf("SQLite state changed: version=%d tables=%s username=%s alias=%+v", version, tables, username, alias)
	}
	t.Logf("stdio PASS: %d tools, %d schemas, all 32 tools called, %d fixture GETs, exit 0, empty stderr, SQLite v%d", len(listed.Tools), len(inputs)+len(outputs), requests.Load(), version)
}
