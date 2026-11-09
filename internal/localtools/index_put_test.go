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
	"time"

	"zeta-assistant/internal/localdb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func indexPutSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB, []localdb.Host, *atomic.Int64) {
	t.Helper()
	ctx, session, db := toolSession(t, func(server *mcp.Server, db *sql.DB) {
		RegisterIndexFind(server, db)
		RegisterIndexPut(server, db)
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

func indexPutResult(t *testing.T, result *mcp.CallToolResult) indexPutOutput {
	t.Helper()
	if result.IsError && len(result.Content) > 0 {
		if text, ok := result.Content[0].(*mcp.TextContent); ok {
			t.Fatalf("index_put failed: %s", text.Text)
		}
	}
	successJSON(t, result)
	raw := []byte(result.Content[0].(*mcp.TextContent).Text)
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if err := resolvePublishedSchema(t, mustLoadSchema("index_put.output.json")).Validate(value); err != nil {
		t.Fatalf("output schema: %v; %s", err, raw)
	}
	var output indexPutOutput
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatal(err)
	}
	return output
}

func TestIndexPutMCP(t *testing.T) {
	ctx, session, db, hosts, requests := indexPutSession(t)
	args := map[string]any{"area": "scenarios", "path": "pay/mappings/a.json", "kind": "file"}
	checkIndexError(t, call(t, ctx, session, "index_put", args))
	args["host"] = "first"
	created := indexPutResult(t, call(t, ctx, session, "index_put", args))
	if created.Entry.Summary != nil || created.Entry.LastSeenAt != nil || created.Entry.Path != args["path"] || created.Entry.Kind != "file" {
		t.Fatalf("created: %+v", created)
	}
	if _, err := time.Parse("2006-01-02T15:04:05.000Z", created.Entry.UpdatedAt); err != nil || len(created.Entry.UpdatedAt) != 24 {
		t.Fatalf("date %q: %v", created.Entry.UpdatedAt, err)
	}
	if _, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias, UsernameSet: true, Username: new("user")}); err != nil {
		t.Fatal(err)
	}
	before, err := localdb.GetSettings(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	delete(args, "host")
	const oldDate = "2000-01-01T00:00:00.000Z"
	const seenDate = "2001-02-03T04:05:06.007Z"
	cases := []struct {
		name, kind    string
		set           bool
		summary, want *string
		changed       bool
	}{
		{"omitted null", "file", false, nil, nil, false},
		{"set string", "file", true, new(" Описание "), new(" Описание "), true},
		{"identical string", "file", true, new(" Описание "), new(" Описание "), false},
		{"omitted preserves text", "file", false, nil, new(" Описание "), false},
		{"change kind", "mapping", false, nil, new(" Описание "), true},
		{"identical kind", "mapping", false, nil, new(" Описание "), false},
		{"clear", "mapping", true, nil, nil, true},
		{"already clear", "mapping", true, nil, nil, false},
		{"replace", "mapping", true, new("Другое описание"), new("Другое описание"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.Exec("UPDATE resource_index SET updated_at=?,last_seen_at=? WHERE host_id=? AND area=? AND path=?", oldDate, seenDate, hosts[0].ID, args["area"], args["path"]); err != nil {
				t.Fatal(err)
			}
			args["kind"] = tc.kind
			delete(args, "summary")
			if tc.set {
				if tc.summary == nil {
					args["summary"] = nil
				} else {
					args["summary"] = *tc.summary
				}
			}
			result := indexPutResult(t, call(t, ctx, session, "index_put", args))
			if result.Entry.Kind != tc.kind || !reflect.DeepEqual(result.Entry.Summary, tc.want) {
				t.Fatalf("saved: %+v; want %+v", result, tc)
			}
			if (result.Entry.UpdatedAt != oldDate) != tc.changed {
				t.Fatalf("updatedAt changed=%v: %+v", tc.changed, result)
			}
			if result.Entry.LastSeenAt == nil || *result.Entry.LastSeenAt != seenDate {
				t.Fatalf("observation changed: %+v", result)
			}
			wantHost := localdb.HostContext{ID: hosts[0].ID, Alias: hosts[0].Alias, BaseURL: hosts[0].BaseURL, ProjectID: hosts[0].ProjectID, ProjectName: hosts[0].ProjectName}
			if !reflect.DeepEqual(result.Host, wantHost) {
				t.Fatalf("host snapshot: %+v", result.Host)
			}
			repeated := indexPutResult(t, call(t, ctx, session, "index_put", args))
			if !reflect.DeepEqual(result, repeated) {
				t.Fatalf("identical put changed entry: %+v / %+v", result, repeated)
			}
		})
	}
	explicit := map[string]any{"host": "second", "area": "scenarios", "path": args["path"], "kind": "scenario", "summary": "other host"}
	second := indexPutResult(t, call(t, ctx, session, "index_put", explicit))
	if second.Host.ID != hosts[1].ID || second.Entry.Summary == nil || *second.Entry.Summary != "other host" || second.Entry.LastSeenAt != nil {
		t.Fatalf("explicit host: %+v", second)
	}
	firstPage := indexResult(t, call(t, ctx, session, "index_find", nil))
	secondPage := indexResult(t, call(t, ctx, session, "index_find", map[string]any{"host": "second"}))
	if len(firstPage.Entries) != 1 || firstPage.Entries[0].Summary == nil || *firstPage.Entries[0].Summary != "Другое описание" || len(secondPage.Entries) != 1 || !reflect.DeepEqual(secondPage.Entries[0], second.Entry) {
		t.Fatalf("host isolation: %+v / %+v", firstPage, secondPage)
	}
	nullCreated := indexPutResult(t, call(t, ctx, session, "index_put", map[string]any{"area": "responses", "path": "null", "kind": "file", "summary": nil}))
	if nullCreated.Entry.Summary != nil || nullCreated.Entry.LastSeenAt != nil {
		t.Fatalf("explicit null creation: %+v", nullCreated)
	}
	checkIndexError(t, call(t, ctx, session, "index_put", map[string]any{"host": "missing", "area": "responses", "path": "no fallback", "kind": "file"}))
	after, err := localdb.GetSettings(ctx, db)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("settings changed: %+v %v", after, err)
	}
	if requests.Load() != 0 {
		t.Fatalf("local put contacted HTTP %d times", requests.Load())
	}
}

func TestIndexPutInvalidArgumentsAndStorageErrors(t *testing.T) {
	ctx, session, db, hosts, requests := indexPutSession(t)
	if _, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias}); err != nil {
		t.Fatal(err)
	}
	seedIndex(t, ctx, db, hosts[0].ID, localdb.IndexPut{Area: "responses", Path: "unchanged", Kind: "file", SummarySet: true, Summary: new("original")})
	before, err := localdb.FindIndex(ctx, db, hosts[0].ID, localdb.IndexFindOptions{})
	if err != nil {
		t.Fatal(err)
	}
	schema := resolvePublishedSchema(t, mustLoadSchema("index_put.input.json"))
	base := func() map[string]any { return map[string]any{"area": "responses", "path": "unchanged", "kind": "file"} }
	for _, field := range []string{"area", "path", "kind"} {
		args := base()
		delete(args, field)
		if err := schema.Validate(args); err == nil {
			t.Fatalf("schema accepted missing %s", field)
		}
		checkIndexError(t, call(t, ctx, session, "index_put", args))
	}
	invalid := []map[string]any{
		{"host": nil},
		{"host": ""},
		{"host": " \u2003"},
		{"host": 1},
		{"area": nil},
		{"area": ""},
		{"area": "other"},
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
		{"kind": nil},
		{"kind": ""},
		{"kind": "other"},
		{"kind": true},
		{"kind": "mapping"},
		{"kind": "scenario"},
		{"summary": ""},
		{"summary": " \u2003\n"},
		{"summary": strings.Repeat("🧪", 2049)},
		{"summary": false},
		{"summary": 42},
		{"summary": []any{}},
		{"summary": map[string]any{}},
		{"extra": true},
		{"hostId": hosts[1].ID},
		{"projectId": hosts[1].ProjectID},
		{"updatedAt": "2026-11-04T10:00:00.000Z"},
		{"lastSeenAt": nil},
		{"summarySet": true},
	}
	for _, patch := range invalid {
		args := base()
		for key, value := range patch {
			args[key] = value
		}
		if err := schema.Validate(args); err == nil {
			t.Fatalf("schema accepted invalid input: %v", args)
		}
		checkIndexError(t, call(t, ctx, session, "index_put", args))
	}
	checkIndexError(t, call(t, ctx, session, "index_put", nil))
	after, err := localdb.FindIndex(ctx, db, hosts[0].ID, localdb.IndexFindOptions{})
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("invalid input changed storage: %+v %v", after, err)
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_index_put BEFORE INSERT ON resource_index BEGIN SELECT RAISE(ABORT,'test storage failure'); END`); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "index_put", base()))
	if requests.Load() != 0 {
		t.Fatal("invalid/local put contacted HTTP")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "index_put", base()))
}

func TestIndexPutSchemasAndResourceNames(t *testing.T) {
	ctx, session, _, hosts, requests := indexPutSession(t)
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 2 {
		t.Fatalf("unexpected tools: %+v", listed.Tools)
	}
	var found bool
	for _, tool := range listed.Tools {
		if tool.Name != "index_put" {
			continue
		}
		found = true
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint || tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint || !tool.Annotations.IdempotentHint {
			t.Fatalf("annotations: %+v", tool.Annotations)
		}
	}
	if !found {
		t.Fatal("index_put not registered")
	}
	input := resolvePublishedSchema(t, mustLoadSchema("index_put.input.json"))
	output := resolvePublishedSchema(t, mustLoadSchema("index_put.output.json"))
	summary := strings.Repeat("🧪", 2048)
	paths := []string{"   ", "a/\u2003", "...", "C:name", "back\\slash", "line\nname", "control\u0085name", "a%2Fb+%_#", strings.Repeat("dir/", 1200) + "file", "é", "e\u0301"}
	for _, path := range paths {
		args := map[string]any{"host": "first", "area": "responses", "path": path, "kind": "file", "summary": summary}
		if err := input.Validate(args); err != nil {
			t.Fatalf("valid path rejected: %q %v", path, err)
		}
		result := indexPutResult(t, call(t, ctx, session, "index_put", args))
		if result.Entry.Path != path || result.Entry.Summary == nil || *result.Entry.Summary != summary {
			t.Fatalf("path/summary changed: %+v", result)
		}
	}
	for _, pair := range []struct{ area, kind string }{
		{"scenarios", "scenario"}, {"scenarios", "mapping"}, {"scenarios", "file"}, {"scenarios", "directory"}, {"responses", "directory"},
	} {
		indexPutResult(t, call(t, ctx, session, "index_put", map[string]any{"host": "second", "area": pair.area, "path": "manual/" + pair.kind, "kind": pair.kind}))
	}
	valid := map[string]any{
		"host":  map[string]any{"id": 1, "alias": "first", "baseUrl": hosts[0].BaseURL, "projectId": 1, "projectName": "Индекс"},
		"entry": map[string]any{"area": "scenarios", "path": "pay/mappings/a.json", "kind": "mapping", "summary": nil, "updatedAt": "2026-11-04T10:00:00.000Z", "lastSeenAt": nil},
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
	for _, field := range []string{"host", "entry"} {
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
	for _, field := range []string{"area", "path", "kind", "summary", "updatedAt", "lastSeenAt"} {
		v := clone()
		delete(v["entry"].(map[string]any), field)
		if err := output.Validate(v); err == nil {
			t.Fatalf("entry field not required: %s", field)
		}
	}
	for _, mutate := range []func(map[string]any){
		func(v map[string]any) { v["extra"] = true },
		func(v map[string]any) { v["host"].(map[string]any)["current"] = true },
		func(v map[string]any) { v["entry"].(map[string]any)["extra"] = true },
		func(v map[string]any) { v["entry"] = nil },
		func(v map[string]any) { v["entry"].(map[string]any)["updatedAt"] = "2026-11-04T10:00:00Z" },
		func(v map[string]any) { v["entry"].(map[string]any)["lastSeenAt"] = "2026-11-04T10:00:00.000+00:00" },
	} {
		v := clone()
		mutate(v)
		if err := output.Validate(v); err == nil {
			t.Fatalf("output schema accepted invalid value: %v", v)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("local put contacted HTTP")
	}
}

func TestIndexPutExactHostID(t *testing.T) {
	ctx, session, db, hosts, _ := indexPutSession(t)
	const id = int64(9007199254740993)
	if _, err := db.Exec("UPDATE hosts SET id=? WHERE id=?", id, hosts[0].ID); err != nil {
		t.Fatal(err)
	}
	result := indexPutResult(t, call(t, ctx, session, "index_put", map[string]any{"host": "first", "area": "responses", "path": "exact", "kind": "file"}))
	if result.Host.ID != id {
		t.Fatalf("host ID rounded: %+v", result)
	}
	page := indexResult(t, call(t, ctx, session, "index_find", map[string]any{"host": "first"}))
	if page.Host.ID != id || len(page.Entries) != 1 || !reflect.DeepEqual(page.Entries[0], result.Entry) {
		t.Fatalf("saved under wrong host: %+v", page)
	}
}
