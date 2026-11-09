package localtools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"zeta-assistant/internal/localdb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func knowledgeSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB, []localdb.Host) {
	t.Helper()
	ctx, session, db := toolSession(t, RegisterKnowledgeFind)
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(500)
	}))
	t.Cleanup(func() {
		endpoint.Close()
		if requests.Load() != 0 {
			t.Errorf("knowledge search contacted HTTP %d times", requests.Load())
		}
	})
	var hosts []localdb.Host
	for i, name := range []string{"Общий проект", "Другой проект"} {
		project, err := localdb.CreateProject(ctx, db, name)
		if err != nil {
			t.Fatal(err)
		}
		aliases := []string{"first", "second"}
		if i == 1 {
			aliases = []string{"foreign"}
		}
		for _, alias := range aliases {
			host, err := localdb.AddHost(ctx, db, alias, endpoint.URL+"/__zeta/api", project.ID)
			if err != nil {
				t.Fatal(err)
			}
			hosts = append(hosts, host)
		}
	}
	return ctx, session, db, hosts
}

func seedKnowledge(t *testing.T, ctx context.Context, db *sql.DB, projectID int64, input localdb.KnowledgePut) localdb.KnowledgeEntry {
	t.Helper()
	entry, err := localdb.PutKnowledge(ctx, db, projectID, input)
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func knowledgeResult(t *testing.T, result *mcp.CallToolResult) knowledgeFindOutput {
	t.Helper()
	successJSON(t, result)
	// Клиент SDK декодирует числа через float64. Читаем текстовый JSON
	// в поля int64, чтобы проверить точные значения в сообщении.
	raw := []byte(result.Content[0].(*mcp.TextContent).Text)
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if err := resolvePublishedSchema(t, mustLoadSchema("knowledge_find.output.json")).Validate(value); err != nil {
		t.Fatalf("knowledge output schema: %v; %s", err, raw)
	}
	var page knowledgeFindOutput
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	if page.Entries == nil {
		t.Fatal("entries must be [] rather than null")
	}
	return page
}

func TestKnowledgeFindMCPProjectFiltersAndNoChanges(t *testing.T) {
	ctx, session, db, hosts := knowledgeSession(t)
	missing := call(t, ctx, session, "knowledge_find", nil)
	checkIndexError(t, missing)
	if !strings.Contains(missing.Content[0].(*mcp.TextContent).Text, "no current host selected") {
		t.Fatal("context error lost")
	}
	empty := knowledgeResult(t, call(t, ctx, session, "knowledge_find", map[string]any{"host": "second"}))
	if len(empty.Entries) != 0 || empty.HasMore || empty.Limit != 20 || empty.Offset != 0 {
		t.Fatalf("empty project: %+v", empty)
	}
	foreign := seedKnowledge(t, ctx, db, hosts[2].ProjectID, localdb.KnowledgePut{Title: "foreign", Body: "Body", Sources: []string{"source"}})
	inputs := []localdb.KnowledgePut{
		{Title: "Project note", Body: "BodyOnly", Sources: []string{"host=first; historical", "same", "same"}},
		{Area: new("scenarios"), Title: "Area note", Body: "Body", Sources: []string{"source"}},
		{Area: new("responses"), Title: "Response area", Body: "Body", Sources: []string{"source"}},
		{Area: new("scenarios"), Path: new("folder"), Title: "Folder", Body: "Body", Sources: []string{"source"}},
		{Area: new("scenarios"), Path: new("folder/A%_\\Ж.json"), Title: "Needle", Body: "Body", Sources: []string{"quoted \"value\"\nСчёт\x00После"}},
		{Area: new("scenarios"), Path: new("folder2/a"), Title: "needle", Body: "Body", Sources: []string{"source"}},
		{Area: new("responses"), Path: new("folder/a"), Title: "Response file", Body: "Body", Sources: []string{"source"}},
	}
	var all []localdb.KnowledgeEntry
	for _, input := range inputs {
		all = append(all, seedKnowledge(t, ctx, db, hosts[0].ProjectID, input))
	}
	card := seedIndex(t, ctx, db, hosts[0].ID, localdb.IndexPut{Area: "responses", Path: "hint", Kind: "file"})
	before, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias, UsernameSet: true, Username: new("user")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args map[string]any
		want []localdb.KnowledgeEntry
	}{
		{"all areas", nil, all},
		{"null area", map[string]any{"area": nil}, all[:1]},
		{"scenario area", map[string]any{"area": "scenarios"}, []localdb.KnowledgeEntry{all[1], all[3], all[4], all[5]}},
		{"response area", map[string]any{"area": "responses"}, []localdb.KnowledgeEntry{all[2], all[6]}},
		{"prefix slash", map[string]any{"area": "scenarios", "pathPrefix": "folder/"}, all[4:5]},
		{"prefix partial", map[string]any{"area": "scenarios", "pathPrefix": "folder"}, all[3:6]},
		{"prefix literal", map[string]any{"area": "scenarios", "pathPrefix": "folder/A%_\\"}, all[4:5]},
		{"prefix case", map[string]any{"area": "scenarios", "pathPrefix": "Folder/"}, nil},
		{"id", map[string]any{"id": all[4].ID}, all[4:5]},
		{"foreign id", map[string]any{"id": foreign.ID}, nil},
		{"missing id", map[string]any{"id": int64(math.MaxInt64)}, nil},
		{"id area AND", map[string]any{"id": all[4].ID, "area": "responses"}, nil},
		{"id null area AND", map[string]any{"id": all[4].ID, "area": nil}, nil},
		{"id text AND", map[string]any{"id": all[4].ID, "q": "missing"}, nil},
		{"id retains pagination", map[string]any{"id": all[4].ID, "offset": 1}, nil},
		{"all filters", map[string]any{"id": all[4].ID, "area": "scenarios", "pathPrefix": "folder/", "q": "Needle", "limit": 1, "offset": 0}, all[4:5]},
		{"body", map[string]any{"q": "BodyOnly"}, all[:1]},
		{"decoded source", map[string]any{"q": "\"VALUE\"\nсЧЁТ"}, all[4:5]},
		{"after NUL source", map[string]any{"q": "ПОСЛЕ"}, all[4:5]},
		{"NUL source", map[string]any{"q": "СЧЁТ\x00ПОСЛЕ"}, all[4:5]},
		{"source history", map[string]any{"q": "host=first"}, all[:1]},
		{"literal wildcards", map[string]any{"q": "%_"}, all[4:5]},
		{"case insensitive", map[string]any{"q": "needle"}, all[4:6]},
		{"empty q", map[string]any{"q": ""}, all},
		{"SQL punctuation", map[string]any{"q": "' OR 1=1 --"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := knowledgeResult(t, call(t, ctx, session, "knowledge_find", tc.args))
			want := tc.want
			if want == nil {
				want = []localdb.KnowledgeEntry{}
			}
			limit, offset := 20, int64(0)
			if tc.args != nil && tc.args["limit"] != nil {
				limit = tc.args["limit"].(int)
			}
			if tc.args != nil && tc.args["offset"] != nil {
				offset = int64(tc.args["offset"].(int))
			}
			if !reflect.DeepEqual(page.Entries, want) || page.HasMore || page.Limit != limit || page.Offset != offset ||
				page.Host.ID != hosts[0].ID || page.Host.ProjectID != hosts[0].ProjectID || page.Host.ProjectName != hosts[0].ProjectName {
				t.Fatalf("page %+v; want %+v", page, want)
			}
		})
	}
	omitted, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "knowledge_find"})
	if err != nil {
		t.Fatal(err)
	}
	if page := knowledgeResult(t, omitted); !reflect.DeepEqual(page.Entries, all) {
		t.Fatal("omitted arguments changed search")
	}
	for _, tc := range []struct {
		alias string
		want  []localdb.KnowledgeEntry
	}{
		{"second", all}, {"foreign", []localdb.KnowledgeEntry{foreign}},
	} {
		page := knowledgeResult(t, call(t, ctx, session, "knowledge_find", map[string]any{"host": tc.alias}))
		if page.Host.Alias != tc.alias || !reflect.DeepEqual(page.Entries, tc.want) {
			t.Fatalf("project isolation: %+v", page)
		}
	}
	unknown := call(t, ctx, session, "knowledge_find", map[string]any{"host": "missing"})
	checkIndexError(t, unknown)
	if !strings.Contains(unknown.Content[0].(*mcp.TextContent).Text, "host not found") {
		t.Fatal("unknown host fell back")
	}
	after, err := localdb.GetSettings(ctx, db)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("settings changed: %+v %v", after, err)
	}
	index, err := localdb.FindIndex(ctx, db, hosts[0].ID, localdb.IndexFindOptions{})
	if err != nil || !reflect.DeepEqual(index.Entries, []localdb.IndexEntry{card}) {
		t.Fatalf("index changed: %+v %v", index, err)
	}
	for _, tc := range []struct {
		project int64
		want    []localdb.KnowledgeEntry
	}{
		{hosts[0].ProjectID, all}, {hosts[2].ProjectID, []localdb.KnowledgeEntry{foreign}},
	} {
		page, err := localdb.FindKnowledge(ctx, db, tc.project, localdb.KnowledgeFindOptions{})
		if err != nil || !reflect.DeepEqual(page.Entries, tc.want) {
			t.Fatalf("knowledge changed: %+v %v", page, err)
		}
	}
}

func TestKnowledgeFindPaginationMCP(t *testing.T) {
	ctx, session, db, hosts := knowledgeSession(t)
	var all []localdb.KnowledgeEntry
	for i := range 25 {
		body := "ordinary"
		if i%3 == 0 {
			body = "selected"
		}
		all = append(all, seedKnowledge(t, ctx, db, hosts[0].ProjectID, localdb.KnowledgePut{Title: string(rune('Z' - i)), Body: body, Sources: []string{"source"}}))
	}
	for _, tc := range []struct {
		args                map[string]any
		start, count, limit int
		offset              int64
		more                bool
	}{
		{map[string]any{}, 0, 20, 20, 0, true},
		{map[string]any{"offset": 20}, 20, 5, 20, 20, false},
		{map[string]any{"limit": 1, "offset": 24}, 24, 1, 1, 24, false},
		{map[string]any{"limit": 100}, 0, 25, 100, 0, false},
		{map[string]any{"offset": 25}, 0, 0, 20, 25, false},
		{map[string]any{"offset": json.Number("1.0"), "limit": json.Number("1e0")}, 1, 1, 1, 1, true},
		{map[string]any{"q": "selected", "limit": 1, "offset": 1}, 3, 1, 1, 1, true},
	} {
		tc.args["host"] = "first"
		page := knowledgeResult(t, call(t, ctx, session, "knowledge_find", tc.args))
		if len(page.Entries) != tc.count || page.Limit != tc.limit || page.Offset != tc.offset || page.HasMore != tc.more {
			t.Fatalf("pagination: %+v; want %+v", page, tc)
		}
		if tc.count > 0 && page.Entries[0].ID != all[tc.start].ID {
			t.Fatal("filters/order/pagination changed")
		}
	}
}

func TestKnowledgeFindExactIntegersMCP(t *testing.T) {
	ctx, session, db, hosts := knowledgeSession(t)
	const large = int64(9007199254740993)
	if _, err := db.Exec("INSERT INTO projects(id,name) VALUES(?,?)", large, "Large"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO hosts(id,project_id,alias,base_url) VALUES(?,?,?,?)", large, large, "large", hosts[0].BaseURL); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{large, math.MaxInt64} {
		entry := seedKnowledge(t, ctx, db, large, localdb.KnowledgePut{Title: "Large", Body: "Body", Sources: []string{"source"}})
		if _, err := db.Exec("UPDATE knowledge SET id=? WHERE id=?", id, entry.ID); err != nil {
			t.Fatal(err)
		}
	}
	page := knowledgeResult(t, call(t, ctx, session, "knowledge_find", map[string]any{"host": "large"}))
	if page.Host.ID != large || page.Host.ProjectID != large || len(page.Entries) != 2 || page.Entries[0].ID != large || page.Entries[1].ID != math.MaxInt64 {
		t.Fatalf("rounded wire IDs: %+v", page)
	}
	for _, number := range []json.Number{"9007199254740993", "9223372036854775807", "9007199254740993.0"} {
		page := knowledgeResult(t, call(t, ctx, session, "knowledge_find", map[string]any{"host": "large", "id": number}))
		want := large
		if number == "9223372036854775807" {
			want = math.MaxInt64
		}
		if len(page.Entries) != 1 || page.Entries[0].ID != want {
			t.Fatalf("rounded id filter: %+v", page)
		}
	}
	for _, offset := range []int64{large, math.MaxInt64} {
		page := knowledgeResult(t, call(t, ctx, session, "knowledge_find", map[string]any{"host": "large", "offset": offset}))
		if page.Offset != offset || len(page.Entries) != 0 || page.HasMore {
			t.Fatalf("rounded offset: %+v", page)
		}
	}
}

func TestKnowledgeFindValidationAndStorageErrors(t *testing.T) {
	ctx, session, db, hosts := knowledgeSession(t)
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 1 || listed.Tools[0].Name != "knowledge_find" {
		t.Fatalf("unexpected tools: %+v", listed)
	}
	tool := listed.Tools[0]
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
		t.Fatalf("annotations: %+v", tool.Annotations)
	}
	input := resolvePublishedSchema(t, tool.InputSchema)
	for _, args := range []map[string]any{
		{"host": nil}, {"host": ""}, {"host": " \u2003"}, {"host": 1},
		{"id": nil}, {"id": 0}, {"id": -1}, {"id": 1.5}, {"id": "1"},
		{"area": ""}, {"area": "Scenarios"}, {"area": true},
		{"pathPrefix": "a"}, {"area": nil, "pathPrefix": "a"}, {"area": "responses", "pathPrefix": nil},
		{"area": "responses", "pathPrefix": ""}, {"area": "responses", "pathPrefix": "a\x00b"},
		{"q": nil}, {"q": 1}, {"q": strings.Repeat("🧪", 257)},
		{"limit": nil}, {"limit": 0}, {"limit": 101}, {"limit": 1.5}, {"offset": nil}, {"offset": -1}, {"offset": 1.5},
		{"path": "a"}, {"kind": "file"}, {"projectId": hosts[0].ProjectID}, {"hostId": hosts[0].ID}, {"extra": true},
	} {
		if err := input.Validate(args); err == nil {
			t.Fatalf("published schema accepted %v", args)
		}
		checkIndexError(t, call(t, ctx, session, "knowledge_find", args))
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := findKnowledge(ctx, nil, raw, input); err == nil {
			t.Fatal("invalid input reached host resolution")
		}
	}
	for _, field := range []string{"id", "offset", "limit"} {
		for _, number := range []json.Number{"1.00000000000000000000001", "9223372036854775808", "-0.00000000000000000000001"} {
			args := map[string]any{"host": "first", field: number}
			checkIndexError(t, call(t, ctx, session, "knowledge_find", args))
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := findKnowledge(ctx, nil, raw, input); err == nil {
				t.Fatal("invalid exact number reached host resolution")
			}
		}
	}
	for _, raw := range []json.RawMessage{json.RawMessage("{"), json.RawMessage("null"), json.RawMessage("[]"), json.RawMessage("1")} {
		if _, err := findKnowledge(ctx, nil, raw, input); err == nil {
			t.Fatalf("invalid root accepted: %s", raw)
		}
	}
	valid := map[string]any{"host": "first", "area": "responses", "pathPrefix": strings.Repeat("folder/", 700), "q": strings.Repeat("🧪", 256), "limit": 100}
	knowledgeResult(t, call(t, ctx, session, "knowledge_find", valid))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := findKnowledge(canceled, db, json.RawMessage("{\"host\":\"first\"}"), input); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	entry := seedKnowledge(t, ctx, db, hosts[0].ProjectID, localdb.KnowledgePut{Title: "Note", Body: "Body", Sources: []string{"source"}})
	if _, err := db.Exec("UPDATE knowledge SET sources='[1]' WHERE id=?", entry.ID); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "knowledge_find", map[string]any{"host": "first"}))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "knowledge_find", map[string]any{"host": "first"}))
}

func TestKnowledgeFindOutputSchema(t *testing.T) {
	ctx, session, db, hosts := knowledgeSession(t)
	seedKnowledge(t, ctx, db, hosts[0].ProjectID, localdb.KnowledgePut{Title: "Title", Body: "Body", Sources: []string{"source"}})
	raw := successJSON(t, call(t, ctx, session, "knowledge_find", map[string]any{"host": "first"}))
	schema := resolvePublishedSchema(t, mustLoadSchema("knowledge_find.output.json"))
	clone := func() map[string]any {
		var value map[string]any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	for _, pair := range []struct{ area, path any }{
		{nil, nil}, {"scenarios", nil}, {"responses", nil}, {"scenarios", "folder/a"}, {"responses", "A%_\\Ж"},
	} {
		value := clone()
		entry := value["entries"].([]any)[0].(map[string]any)
		entry["area"], entry["path"] = pair.area, pair.path
		if err := schema.Validate(value); err != nil {
			t.Fatalf("valid association rejected: %+v %v", pair, err)
		}
	}
	for _, object := range []struct {
		name         string
		fields       []string
		selectObject func(map[string]any) map[string]any
	}{
		{"page", []string{"host", "entries", "limit", "offset", "hasMore"}, func(v map[string]any) map[string]any { return v }},
		{"host", []string{"id", "alias", "baseUrl", "projectId", "projectName"}, func(v map[string]any) map[string]any { return v["host"].(map[string]any) }},
		{"entry", []string{"id", "area", "path", "title", "body", "sources", "updatedAt"}, func(v map[string]any) map[string]any { return v["entries"].([]any)[0].(map[string]any) }},
	} {
		for _, field := range append(object.fields, "extra") {
			value := clone()
			if field == "extra" {
				object.selectObject(value)[field] = true
			} else {
				delete(object.selectObject(value), field)
			}
			if err := schema.Validate(value); err == nil {
				t.Fatalf("%s field constraint lost: %s", object.name, field)
			}
		}
	}
	for _, mutation := range []func(map[string]any){
		func(e map[string]any) { e["id"] = 0 },
		func(e map[string]any) { e["area"] = "other" },
		func(e map[string]any) { e["path"] = "file" },
		func(e map[string]any) { e["area"] = "responses"; e["path"] = "a/../b" },
		func(e map[string]any) { e["area"] = "responses"; e["path"] = "a\x00b" },
		func(e map[string]any) { e["title"] = "" },
		func(e map[string]any) { e["title"] = strings.Repeat("🧪", 257) },
		func(e map[string]any) { e["body"] = " \u2003" },
		func(e map[string]any) { e["body"] = strings.Repeat("x", 8193) },
		func(e map[string]any) { e["sources"] = []any{} },
		func(e map[string]any) { e["sources"] = []any{1} },
		func(e map[string]any) { e["sources"] = []any{""} },
		func(e map[string]any) {
			e["sources"] = []any{"source", "source", "source", "source", "source", "source", "source", "source", "source"}
		},
		func(e map[string]any) { e["updatedAt"] = "2026-11-04T10:00:00Z" },
		func(e map[string]any) { e["updatedAt"] = "2026-11-04T10:00:00.000+00:00" },
	} {
		value := clone()
		mutation(value["entries"].([]any)[0].(map[string]any))
		if err := schema.Validate(value); err == nil {
			t.Fatalf("invalid knowledge entry accepted: %v", value)
		}
	}
}
