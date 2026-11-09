package localtools

import (
	"context"
	"database/sql"
	"encoding/json"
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

func indexSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB, []localdb.Host, *atomic.Int64) {
	t.Helper()
	ctx, session, db := toolSession(t, RegisterIndexFind)
	requests := new(atomic.Int64)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	t.Cleanup(endpoint.Close)
	project, err := localdb.CreateProject(ctx, db, "Индекс")
	if err != nil {
		t.Fatal(err)
	}
	var hosts []localdb.Host
	for _, alias := range []string{"first", "second"} {
		host, err := localdb.AddHost(ctx, db, alias, endpoint.URL+"/__zeta/api", project.ID)
		if err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, host)
	}
	return ctx, session, db, hosts, requests
}

func seedIndex(t *testing.T, ctx context.Context, db *sql.DB, hostID int64, input localdb.IndexPut) localdb.IndexEntry {
	t.Helper()
	entry, err := localdb.PutIndex(ctx, db, hostID, input)
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func indexResult(t *testing.T, result *mcp.CallToolResult) indexFindOutput {
	t.Helper()
	if result.IsError && len(result.Content) > 0 {
		if text, ok := result.Content[0].(*mcp.TextContent); ok {
			t.Fatalf("index_find failed: %s", text.Text)
		}
	}
	successJSON(t, result)
	// Клиент SDK декодирует числа structuredContent через float64.
	// Проверяем текстовый JSON, чтобы сохранить точные int64 в сообщении.
	raw := []byte(result.Content[0].(*mcp.TextContent).Text)
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if err := resolvePublishedSchema(t, mustLoadSchema("index_find.output.json")).Validate(value); err != nil {
		t.Fatalf("output schema: %v; %s", err, raw)
	}
	var page indexFindOutput
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	if page.Entries == nil {
		t.Fatal("entries must be [] rather than null")
	}
	return page
}

func checkIndexError(t *testing.T, result *mcp.CallToolResult) {
	t.Helper()
	if !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
		t.Fatalf("expected local error: %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok || strings.TrimSpace(text.Text) == "" {
		t.Fatalf("missing useful error: %+v", result)
	}
}

func TestIndexFindMCP(t *testing.T) {
	ctx, session, db, hosts, requests := indexSession(t)
	checkIndexError(t, call(t, ctx, session, "index_find", nil))
	empty := indexResult(t, call(t, ctx, session, "index_find", map[string]any{"host": "second"}))
	if len(empty.Entries) != 0 || empty.HasMore || empty.Limit != 20 || empty.Offset != 0 || empty.Host.ID != hosts[1].ID {
		t.Fatalf("empty page: %+v", empty)
	}
	inputs := []localdb.IndexPut{
		{Area: "responses", Path: "A%_\\Ж.txt", Kind: "file", SummarySet: true, Summary: new("Счёт До\x00После")},
		{Area: "responses", Path: "папка", Kind: "directory"},
		{Area: "responses", Path: "папка/   ", Kind: "file"},
		{Area: "responses", Path: "папка/ответ.txt", Kind: "file"},
		{Area: "responses", Path: "папка2/a", Kind: "file"},
		{Area: "scenarios", Path: "pay", Kind: "scenario"},
		{Area: "scenarios", Path: "pay/mappings/A.json", Kind: "mapping", SummarySet: true, Summary: new("Needle")},
		{Area: "scenarios", Path: "pay/mappings/a.JSON", Kind: "file", SummarySet: true, Summary: new("needle")},
	}
	var want []localdb.IndexEntry
	for _, input := range inputs {
		want = append(want, seedIndex(t, ctx, db, hosts[0].ID, input))
	}
	other := seedIndex(t, ctx, db, hosts[1].ID, inputs[6])
	if _, err := db.Exec("UPDATE resource_index SET last_seen_at=? WHERE host_id=? AND area=? AND path=?", "2026-11-04T10:00:00.007Z", hosts[0].ID, want[0].Area, want[0].Path); err != nil {
		t.Fatal(err)
	}
	want[0].LastSeenAt = new("2026-11-04T10:00:00.007Z")
	if _, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias, UsernameSet: true, Username: new("user")}); err != nil {
		t.Fatal(err)
	}
	settingsBefore, err := localdb.GetSettings(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args map[string]any
		want []localdb.IndexEntry
	}{
		{"default", nil, want},
		{"area", map[string]any{"area": "scenarios"}, want[5:]},
		{"kind across areas", map[string]any{"kind": "mapping"}, want[6:7]},
		{"combined", map[string]any{"area": "scenarios", "kind": "mapping", "pathPrefix": "pay/", "q": "Needle"}, want[6:7]},
		{"wildcards literal", map[string]any{"q": "%_"}, want[:1]},
		{"backslash literal", map[string]any{"q": "\\"}, want[:1]},
		{"Unicode summary", map[string]any{"q": "сЧЁТ"}, want[:1]},
		{"after NUL", map[string]any{"q": "ПОСЛЕ"}, want[:1]},
		{"NUL literal", map[string]any{"q": "\x00после"}, want[:1]},
		{"case lower", map[string]any{"q": "needle"}, want[6:]},
		{"case upper", map[string]any{"q": "Needle"}, want[6:]},
		{"prefix slash", map[string]any{"area": "responses", "pathPrefix": "папка/"}, want[2:4]},
		{"prefix partial", map[string]any{"area": "responses", "pathPrefix": "папка"}, want[1:5]},
		{"prefix literal", map[string]any{"area": "responses", "pathPrefix": "A%_\\"}, want[:1]},
		{"prefix case", map[string]any{"area": "responses", "pathPrefix": "a%_\\"}, []localdb.IndexEntry{}},
		{"empty q", map[string]any{"q": ""}, want},
		{"whitespace q", map[string]any{"q": "   "}, want[2:3]},
		{"no match", map[string]any{"q": "' OR 1=1 --"}, []localdb.IndexEntry{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := indexResult(t, call(t, ctx, session, "index_find", tc.args))
			if !reflect.DeepEqual(page.Entries, tc.want) || page.HasMore || page.Limit != 20 || page.Offset != 0 {
				t.Fatalf("page %+v; want %+v", page, tc.want)
			}
			if page.Host.ID != hosts[0].ID || page.Host.Alias != hosts[0].Alias || page.Host.BaseURL != hosts[0].BaseURL || page.Host.ProjectID != hosts[0].ProjectID || page.Host.ProjectName != "Индекс" {
				t.Fatalf("host snapshot: %+v", page.Host)
			}
		})
	}
	explicit := indexResult(t, call(t, ctx, session, "index_find", map[string]any{"host": "second"}))
	if explicit.Host.ID != hosts[1].ID || !reflect.DeepEqual(explicit.Entries, []localdb.IndexEntry{other}) {
		t.Fatalf("host isolation: %+v", explicit)
	}
	checkIndexError(t, call(t, ctx, session, "index_find", map[string]any{"host": "missing"}))
	settingsAfter, err := localdb.GetSettings(ctx, db)
	if err != nil || !reflect.DeepEqual(settingsBefore, settingsAfter) {
		t.Fatalf("settings changed: %+v %v", settingsAfter, err)
	}
	after, err := localdb.FindIndex(ctx, db, hosts[0].ID, localdb.IndexFindOptions{})
	if err != nil || !reflect.DeepEqual(after.Entries, want) {
		t.Fatalf("search changed cards: %+v %v", after, err)
	}
	if requests.Load() != 0 {
		t.Fatalf("local search contacted HTTP %d times", requests.Load())
	}
}

func TestIndexFindPaginationMCP(t *testing.T) {
	ctx, session, db, hosts, requests := indexSession(t)
	for i := range 25 {
		seedIndex(t, ctx, db, hosts[0].ID, localdb.IndexPut{Area: "responses", Path: string(rune('A' + i)), Kind: "file"})
	}
	cases := []struct {
		args         map[string]any
		count, limit int
		offset       int64
		more         bool
	}{
		{map[string]any{}, 20, 20, 0, true},
		{map[string]any{"offset": 20}, 5, 20, 20, false},
		{map[string]any{"limit": 1, "offset": 24}, 1, 1, 24, false},
		{map[string]any{"limit": 1}, 1, 1, 0, true},
		{map[string]any{"limit": 100}, 25, 100, 0, false},
		{map[string]any{"offset": 25}, 0, 20, 25, false},
		{map[string]any{"offset": int64(math.MaxInt64)}, 0, 20, math.MaxInt64, false},
		{map[string]any{"offset": json.Number("9007199254740993")}, 0, 20, 9007199254740993, false},
		{map[string]any{"offset": json.Number("1.0"), "limit": json.Number("1e0")}, 1, 1, 1, true},
	}
	for _, tc := range cases {
		tc.args["host"] = "first"
		page := indexResult(t, call(t, ctx, session, "index_find", tc.args))
		if len(page.Entries) != tc.count || page.Limit != tc.limit || page.Offset != tc.offset || page.HasMore != tc.more {
			t.Fatalf("pagination %+v; want %+v", page, tc)
		}
		if tc.count > 0 && page.Entries[0].Path != string(rune('A'+tc.offset)) {
			t.Fatalf("incorrect first entry: %+v", page)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("pagination contacted HTTP")
	}
}

func TestIndexFindSchemasAndInvalidArguments(t *testing.T) {
	ctx, session, db, hosts, requests := indexSession(t)
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 1 || listed.Tools[0].Name != "index_find" {
		t.Fatalf("unexpected tools: %+v", listed.Tools)
	}
	tool := listed.Tools[0]
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
		t.Fatalf("annotations: %+v", tool.Annotations)
	}
	input := resolvePublishedSchema(t, tool.InputSchema)
	output := resolvePublishedSchema(t, tool.OutputSchema)
	if _, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias}); err != nil {
		t.Fatal(err)
	}
	invalid := []map[string]any{
		{"host": nil},
		{"host": ""},
		{"host": " \u2003"},
		{"host": 1},
		{"area": nil},
		{"area": ""},
		{"area": "Scenarios"},
		{"kind": nil},
		{"kind": ""},
		{"kind": "other"},
		{"kind": true},
		{"pathPrefix": "a"},
		{"area": nil, "pathPrefix": "a"},
		{"area": "responses", "pathPrefix": nil},
		{"area": "responses", "pathPrefix": ""},
		{"area": "responses", "pathPrefix": "a\x00b"},
		{"area": "responses", "kind": "mapping"},
		{"area": "responses", "kind": "scenario"},
		{"q": nil},
		{"q": true},
		{"q": strings.Repeat("🧪", 257)},
		{"limit": nil},
		{"limit": 0},
		{"limit": -1},
		{"limit": 101},
		{"limit": 1.5},
		{"limit": "20"},
		{"offset": nil},
		{"offset": -1},
		{"offset": 1.5},
		{"offset": "0"},
		{"offset": json.Number("9223372036854775808")},
		{"path": "a"},
		{"hostId": 1},
		{"projectId": 1},
		{"updatedAt": "2026-11-04T10:00:00.000Z"},
		{"extra": true},
	}
	for _, args := range invalid {
		// Проверяем переполнение int64 и на границе обработчика: границы чисел в схемах
		// используют float64, поэтому точный разбор должен отклонить переполнение.
		schemaErr := input.Validate(args)
		if _, overflow := args["offset"].(json.Number); schemaErr == nil && !overflow {
			t.Fatalf("schema accepted invalid args: %v", args)
		}
		checkIndexError(t, call(t, ctx, session, "index_find", args))
	}
	for _, args := range []map[string]any{
		{},
		{"q": ""},
		{"q": strings.Repeat("🧪", 256)},
		{"kind": "mapping"},
		{"area": "scenarios", "kind": "scenario"},
		{"area": "responses", "kind": "directory"},
		{"area": "responses", "pathPrefix": "папка/"},
		{"area": "responses", "pathPrefix": "."},
		{"area": "responses", "pathPrefix": strings.Repeat("long/", 1000)},
	} {
		if err := input.Validate(args); err != nil {
			t.Fatalf("valid args rejected %v: %v", args, err)
		}
		indexResult(t, call(t, ctx, session, "index_find", args))
	}
	// Реальные имена дерева могут содержать управляющие символы и пробелы.
	// Вывод должен сохранять их, обратные слеши и summary с длиной в символах Unicode.
	names := []string{"   ", "a/\u2003", "...", "C:name", "back\\slash", "line\nname", "control\u0085name", strings.Repeat("dir/", 1200) + "file", "é", "e\u0301"}
	for _, name := range names {
		seedIndex(t, ctx, db, hosts[0].ID, localdb.IndexPut{Area: "responses", Path: name, Kind: "file", SummarySet: true, Summary: new(strings.Repeat("🧪", 2048))})
	}
	page := indexResult(t, call(t, ctx, session, "index_find", map[string]any{"limit": 100}))
	if len(page.Entries) != len(names) {
		t.Fatalf("valid resource names lost: %+v", page)
	}
	valid := map[string]any{
		"host":    map[string]any{"id": 1, "alias": "first", "baseUrl": hosts[0].BaseURL, "projectId": 1, "projectName": "Индекс"},
		"entries": []any{map[string]any{"area": "scenarios", "path": "pay/mappings/a.json", "kind": "mapping", "summary": nil, "updatedAt": "2026-11-04T10:00:00.000Z", "lastSeenAt": nil}},
		"limit":   20, "offset": 0, "hasMore": false,
	}
	if err := output.Validate(valid); err != nil {
		t.Fatal(err)
	}
	copyValue := func() map[string]any {
		raw, err := json.Marshal(valid)
		if err != nil {
			t.Fatal(err)
		}
		var clone map[string]any
		if err := json.Unmarshal(raw, &clone); err != nil {
			t.Fatal(err)
		}
		return clone
	}
	for _, field := range []string{"host", "entries", "limit", "offset", "hasMore"} {
		clone := copyValue()
		delete(clone, field)
		if err := output.Validate(clone); err == nil {
			t.Fatalf("optional output field: %s", field)
		}
	}
	for _, field := range []string{"area", "path", "kind", "summary", "updatedAt", "lastSeenAt"} {
		clone := copyValue()
		delete(clone["entries"].([]any)[0].(map[string]any), field)
		if err := output.Validate(clone); err == nil {
			t.Fatalf("optional entry field: %s", field)
		}
	}
	mutations := []func(map[string]any){
		func(v map[string]any) { v["extra"] = true },
		func(v map[string]any) { v["entries"] = nil },
		func(v map[string]any) { v["host"].(map[string]any)["current"] = true },
		func(v map[string]any) { v["entries"].([]any)[0].(map[string]any)["extra"] = true },
		func(v map[string]any) { v["entries"].([]any)[0].(map[string]any)["updatedAt"] = "2026-11-04T10:00:00Z" },
		func(v map[string]any) {
			v["entries"].([]any)[0].(map[string]any)["lastSeenAt"] = "2026-11-04T10:00:00.000+00:00"
		},
		func(v map[string]any) { v["entries"].([]any)[0].(map[string]any)["summary"] = " \u2003" },
		func(v map[string]any) {
			v["entries"].([]any)[0].(map[string]any)["summary"] = strings.Repeat("🧪", 2049)
		},
		func(v map[string]any) { v["entries"].([]any)[0].(map[string]any)["path"] = "a/../b" },
		func(v map[string]any) { v["entries"].([]any)[0].(map[string]any)["area"] = "responses" },
	}
	for i, mutate := range mutations {
		clone := copyValue()
		mutate(clone)
		if err := output.Validate(clone); err == nil {
			t.Fatalf("schema accepted invalid output case %d", i)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("validation contacted HTTP")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "index_find", nil))
}

func TestIndexFindExactIntegers(t *testing.T) {
	ctx, session, db, hosts, _ := indexSession(t)
	const id = int64(9007199254740993)
	if _, err := db.Exec("UPDATE hosts SET id=? WHERE id=?", id, hosts[0].ID); err != nil {
		t.Fatal(err)
	}
	page := indexResult(t, call(t, ctx, session, "index_find", map[string]any{"host": "first", "offset": json.Number("9007199254740993")}))
	if page.Host.ID != id || page.Offset != id {
		t.Fatalf("wire integers rounded: %+v", page)
	}
	for _, args := range []map[string]any{
		{"host": "first", "offset": json.Number("1.00000000000000000000001")},
		{"host": "first", "offset": json.Number("9223372036854775808")},
		{"host": "first", "offset": json.Number("-0.00000000000000000000001")},
		{"host": "first", "limit": json.Number("1.00000000000000000000001")},
	} {
		checkIndexError(t, call(t, ctx, session, "index_find", args))
	}
}
