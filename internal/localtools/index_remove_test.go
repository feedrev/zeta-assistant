package localtools

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"zeta-assistant/internal/localdb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func indexRemoveSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB, []localdb.Host, *atomic.Int64) {
	t.Helper()
	ctx, session, db := toolSession(t, func(server *mcp.Server, db *sql.DB) {
		RegisterIndexFind(server, db)
		RegisterIndexPut(server, db)
		RegisterIndexRemove(server, db)
	})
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

func indexRemoveResult(t *testing.T, result *mcp.CallToolResult) indexRemoveOutput {
	t.Helper()
	if result.IsError && len(result.Content) > 0 {
		if text, ok := result.Content[0].(*mcp.TextContent); ok {
			t.Fatalf("index_remove failed: %s", text.Text)
		}
	}
	successJSON(t, result)
	// Читаем текстовый JSON, чтобы сохранить точные int64 ID при декодировании клиентом.
	raw := []byte(result.Content[0].(*mcp.TextContent).Text)
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if err := resolvePublishedSchema(t, mustLoadSchema("index_remove.output.json")).Validate(value); err != nil {
		t.Fatalf("output schema: %v; %s", err, raw)
	}
	var output indexRemoveOutput
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatal(err)
	}
	return output
}

func TestIndexRemoveMCPCycleAndIsolation(t *testing.T) {
	ctx, session, db, hosts, requests := indexRemoveSession(t)
	const path = "pay/mappings/a.json"
	args := map[string]any{"area": "scenarios", "path": path}
	checkIndexError(t, call(t, ctx, session, "index_remove", args))
	absent := indexRemoveResult(t, call(t, ctx, session, "index_remove", map[string]any{"host": "second", "area": "scenarios", "path": path}))
	if absent.Removed || absent.Host.ID != hosts[1].ID {
		t.Fatalf("absent explicit key: %+v", absent)
	}
	settings, err := localdb.GetSettings(ctx, db)
	if err != nil || settings.CurrentHost != nil {
		t.Fatalf("explicit host changed selection: %+v %v", settings, err)
	}
	if _, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias, UsernameSet: true, Username: new("user")}); err != nil {
		t.Fatal(err)
	}
	beforeSettings, err := localdb.GetSettings(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []map[string]any{
		{"area": "scenarios", "path": path, "kind": "mapping", "summary": "target"},
		{"area": "responses", "path": path, "kind": "file", "summary": "other area"},
		{"area": "scenarios", "path": path + "/child", "kind": "file", "summary": "child"},
		{"area": "scenarios", "path": "pay/mappings/A.json", "kind": "mapping", "summary": "other case"},
		{"area": "scenarios", "path": path + " ", "kind": "file", "summary": "other spacing"},
		{"area": "scenarios", "path": "pay/mappings/a%_.json", "kind": "mapping", "summary": "literal punctuation"},
		{"host": "second", "area": "scenarios", "path": path, "kind": "mapping", "summary": "other host"},
	} {
		indexPutResult(t, call(t, ctx, session, "index_put", input))
	}
	// Задаём другой карточке дату наблюдения, чтобы проверить её сохранность при удалении.
	if _, err := db.Exec("UPDATE resource_index SET last_seen_at=? WHERE host_id=? AND area=? AND path=?", "2026-11-04T10:00:00.007Z", hosts[0].ID, "responses", path); err != nil {
		t.Fatal(err)
	}
	before := indexResult(t, call(t, ctx, session, "index_find", nil))
	secondBefore := indexResult(t, call(t, ctx, session, "index_find", map[string]any{"host": "second"}))
	checkIndexError(t, call(t, ctx, session, "index_remove", map[string]any{"host": "missing", "area": "scenarios", "path": path}))
	for _, removed := range []bool{true, false} {
		result := indexRemoveResult(t, call(t, ctx, session, "index_remove", args))
		if result.Removed != removed || !reflect.DeepEqual(result.Host, before.Host) {
			t.Fatalf("remove result: %+v; want removed %v", result, removed)
		}
	}
	var expected []localdb.IndexEntry
	for _, entry := range before.Entries {
		if entry.Area == "scenarios" && entry.Path == path {
			continue
		}
		expected = append(expected, entry)
	}
	after := indexResult(t, call(t, ctx, session, "index_find", nil))
	if !reflect.DeepEqual(after.Entries, expected) {
		t.Fatalf("other cards changed: %+v; want %+v", after.Entries, expected)
	}
	secondAfter := indexResult(t, call(t, ctx, session, "index_find", map[string]any{"host": "second"}))
	if !reflect.DeepEqual(secondBefore, secondAfter) {
		t.Fatalf("other host changed: %+v / %+v", secondBefore, secondAfter)
	}
	explicit := map[string]any{"host": "second", "area": "scenarios", "path": path}
	for _, removed := range []bool{true, false} {
		result := indexRemoveResult(t, call(t, ctx, session, "index_remove", explicit))
		if result.Removed != removed || !reflect.DeepEqual(result.Host, secondBefore.Host) {
			t.Fatalf("explicit remove: %+v", result)
		}
	}
	empty := indexResult(t, call(t, ctx, session, "index_find", map[string]any{"host": "second"}))
	if len(empty.Entries) != 0 || empty.HasMore {
		t.Fatalf("deleted card still present: %+v", empty)
	}
	current := indexResult(t, call(t, ctx, session, "index_find", nil))
	if !reflect.DeepEqual(after, current) {
		t.Fatal("explicit removal changed current host cards")
	}
	afterSettings, err := localdb.GetSettings(ctx, db)
	if err != nil || !reflect.DeepEqual(beforeSettings, afterSettings) {
		t.Fatalf("settings changed: %+v %v", afterSettings, err)
	}
	if requests.Load() != 0 {
		t.Fatalf("local remove contacted HTTP %d times", requests.Load())
	}
}

func TestIndexRemoveInvalidArgumentsAndStorageErrors(t *testing.T) {
	ctx, session, db, hosts, requests := indexRemoveSession(t)
	if _, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias}); err != nil {
		t.Fatal(err)
	}
	seedIndex(t, ctx, db, hosts[0].ID, localdb.IndexPut{Area: "responses", Path: "unchanged", Kind: "file", SummarySet: true, Summary: new("original")})
	before := indexResult(t, call(t, ctx, session, "index_find", nil))
	schema := resolvePublishedSchema(t, mustLoadSchema("index_remove.input.json"))
	base := func() map[string]any { return map[string]any{"area": "responses", "path": "unchanged"} }
	for _, field := range []string{"area", "path"} {
		args := base()
		delete(args, field)
		if err := schema.Validate(args); err == nil {
			t.Fatalf("schema accepted missing %s", field)
		}
		checkIndexError(t, call(t, ctx, session, "index_remove", args))
	}
	invalid := []map[string]any{
		{"host": nil},
		{"host": ""},
		{"host": " \u2003"},
		{"host": 1},
		{"area": nil},
		{"area": ""},
		{"area": "Scenarios"},
		{"area": true},
		{"path": nil},
		{"path": ""},
		{"path": 7},
		{"path": "/a"},
		{"path": "a/"},
		{"path": "a//b"},
		{"path": "."},
		{"path": ".."},
		{"path": "a/./b"},
		{"path": "a/../b"},
		{"path": "a\x00b"},
		{"pathPrefix": "unchanged"},
		{"q": "unchanged"},
		{"kind": "file"},
		{"summary": nil},
		{"limit": 1},
		{"offset": 0},
		{"hostId": hosts[1].ID},
		{"projectId": hosts[1].ProjectID},
		{"all": true},
		{"extra": true},
		{"updatedAt": "2026-11-04T10:00:00.000Z"},
		{"lastSeenAt": nil},
	}
	for _, patch := range invalid {
		args := base()
		for key, value := range patch {
			args[key] = value
		}
		if err := schema.Validate(args); err == nil {
			t.Fatalf("schema accepted invalid args: %v", args)
		}
		checkIndexError(t, call(t, ctx, session, "index_remove", args))
	}
	checkIndexError(t, call(t, ctx, session, "index_remove", nil))
	checkIndexError(t, call(t, ctx, session, "index_remove", map[string]any{"host": "missing", "area": "responses", "path": "unchanged"}))
	after := indexResult(t, call(t, ctx, session, "index_find", nil))
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("invalid input changed cards: %+v / %+v", before, after)
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_index_remove BEFORE DELETE ON resource_index BEGIN SELECT RAISE(ABORT,'test storage failure'); END`); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "index_remove", base()))
	unchanged := indexResult(t, call(t, ctx, session, "index_find", nil))
	if !reflect.DeepEqual(before, unchanged) {
		t.Fatal("failed deletion changed storage")
	}
	if requests.Load() != 0 {
		t.Fatal("remove/validation contacted HTTP")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "index_remove", base()))
}

func TestIndexRemoveSchemasAndLiteralPaths(t *testing.T) {
	ctx, session, _, hosts, requests := indexRemoveSession(t)
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 3 {
		t.Fatalf("unexpected tools: %+v", listed.Tools)
	}
	found := false
	for _, tool := range listed.Tools {
		if tool.Name != "index_remove" {
			continue
		}
		found = true
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint || !tool.Annotations.IdempotentHint {
			t.Fatalf("annotations: %+v", tool.Annotations)
		}
	}
	if !found {
		t.Fatal("index_remove not registered")
	}
	input := resolvePublishedSchema(t, mustLoadSchema("index_remove.input.json"))
	output := resolvePublishedSchema(t, mustLoadSchema("index_remove.output.json"))
	paths := []string{"   ", "a/\u2003", "...", "C:name", "back\\slash", "line\nname", "control\u0085name", "a%2Fb+%_#", strings.Repeat("dir/", 1200) + "file", "é", "e\u0301", "a%_.txt", "aXX.txt"}
	for _, path := range paths {
		indexPutResult(t, call(t, ctx, session, "index_put", map[string]any{"host": "first", "area": "responses", "path": path, "kind": "file"}))
	}
	for i, path := range paths {
		args := map[string]any{"host": "first", "area": "responses", "path": path}
		if err := input.Validate(args); err != nil {
			t.Fatalf("valid key rejected: %q %v", path, err)
		}
		result := indexRemoveResult(t, call(t, ctx, session, "index_remove", args))
		if !result.Removed {
			t.Fatalf("exact key not removed: %q", path)
		}
		repeated := indexRemoveResult(t, call(t, ctx, session, "index_remove", args))
		if repeated.Removed {
			t.Fatalf("repeated removal: %q", path)
		}
		remaining := indexResult(t, call(t, ctx, session, "index_find", map[string]any{"host": "first", "limit": 100}))
		if len(remaining.Entries) != len(paths)-i-1 {
			t.Fatalf("wrong keys removed for %q: %+v", path, remaining)
		}
	}
	valid := map[string]any{
		"host":    map[string]any{"id": hosts[0].ID, "alias": "first", "baseUrl": hosts[0].BaseURL, "projectId": hosts[0].ProjectID, "projectName": "Индекс"},
		"removed": false,
	}
	if err := output.Validate(valid); err != nil {
		t.Fatal(err)
	}
	clone := func() map[string]any {
		raw, err := json.Marshal(valid)
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, field := range []string{"host", "removed"} {
		v := clone()
		delete(v, field)
		if err := output.Validate(v); err == nil {
			t.Fatalf("output field not required: %s", field)
		}
	}
	for _, field := range []string{"id", "alias", "baseUrl", "projectId", "projectName"} {
		v := clone()
		delete(v["host"].(map[string]any), field)
		if err := output.Validate(v); err == nil {
			t.Fatalf("host field not required: %s", field)
		}
	}
	for _, mutate := range []func(map[string]any){
		func(v map[string]any) { v["extra"] = true },
		func(v map[string]any) { v["host"].(map[string]any)["current"] = true },
		func(v map[string]any) { v["host"] = nil },
		func(v map[string]any) { v["removed"] = nil },
		func(v map[string]any) { v["removed"] = "false" },
		func(v map[string]any) { v["removed"] = 0 },
	} {
		v := clone()
		mutate(v)
		if err := output.Validate(v); err == nil {
			t.Fatalf("output schema accepted invalid value: %v", v)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("local remove contacted HTTP")
	}
}

func TestIndexRemoveExactHostID(t *testing.T) {
	ctx, session, db, hosts, requests := indexRemoveSession(t)
	const id = int64(9007199254740993)
	if _, err := db.Exec("UPDATE hosts SET id=? WHERE id=?", id, hosts[0].ID); err != nil {
		t.Fatal(err)
	}
	indexPutResult(t, call(t, ctx, session, "index_put", map[string]any{"host": "first", "area": "responses", "path": "exact", "kind": "file"}))
	args := map[string]any{"host": "first", "area": "responses", "path": "exact"}
	for _, want := range []bool{true, false} {
		result := indexRemoveResult(t, call(t, ctx, session, "index_remove", args))
		if result.Host.ID != id || result.Removed != want {
			t.Fatalf("incorrect host/key: %+v", result)
		}
	}
	page := indexResult(t, call(t, ctx, session, "index_find", map[string]any{"host": "first"}))
	if page.Host.ID != id || len(page.Entries) != 0 {
		t.Fatalf("removed under wrong host: %+v", page)
	}
	if requests.Load() != 0 {
		t.Fatal("large-ID removal contacted HTTP")
	}
}
