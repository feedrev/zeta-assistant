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
	"time"

	"zeta-assistant/internal/localdb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func knowledgePutSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB, []localdb.Host) {
	t.Helper()
	ctx, session, db := toolSession(t, func(server *mcp.Server, db *sql.DB) {
		RegisterKnowledgeFind(server, db)
		RegisterKnowledgePut(server, db)
	})
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(500)
	}))
	t.Cleanup(func() {
		endpoint.Close()
		if requests.Load() != 0 {
			t.Errorf("knowledge put contacted HTTP %d times", requests.Load())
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

func knowledgePutResult(t *testing.T, result *mcp.CallToolResult) knowledgePutOutput {
	t.Helper()
	successJSON(t, result)
	raw := []byte(result.Content[0].(*mcp.TextContent).Text)
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if err := resolvePublishedSchema(t, mustLoadSchema("knowledge_put.output.json")).Validate(value); err != nil {
		t.Fatalf("knowledge put output schema: %v; %s", err, raw)
	}
	var output knowledgePutOutput
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatal(err)
	}
	return output
}

func TestKnowledgePutMCPCreateReplaceAndDates(t *testing.T) {
	ctx, session, db, hosts := knowledgePutSession(t)
	args := map[string]any{"title": " Title ", "body": " Body\n", "sources": []string{" host=first; <historical> ", "quoted \"value\"\n", "same", "same"}, "area": "scenarios", "path": "folder/A%_\\Ж"}
	absent := call(t, ctx, session, "knowledge_put", args)
	checkIndexError(t, absent)
	if !strings.Contains(absent.Content[0].(*mcp.TextContent).Text, "no current host selected") {
		t.Fatal("context error lost")
	}
	args["host"] = "first"
	created := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
	if created.Entry.ID <= 0 || created.Entry.Title != args["title"] || created.Entry.Body != args["body"] ||
		!reflect.DeepEqual(created.Entry.Sources, args["sources"]) || created.Entry.Area == nil || *created.Entry.Area != "scenarios" ||
		created.Entry.Path == nil || *created.Entry.Path != args["path"] {
		t.Fatalf("creation changed fields: %+v", created)
	}
	if _, err := time.Parse("2006-01-02T15:04:05.000Z", created.Entry.UpdatedAt); err != nil || len(created.Entry.UpdatedAt) != 24 {
		t.Fatalf("date: %+v %v", created.Entry, err)
	}
	if _, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias, UsernameSet: true, Username: new("user")}); err != nil {
		t.Fatal(err)
	}
	settings, err := localdb.GetSettings(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	var cards []localdb.IndexEntry
	for _, host := range hosts {
		cards = append(cards, seedIndex(t, ctx, db, host.ID, localdb.IndexPut{Area: "responses", Path: "hint", Kind: "file"}))
	}
	delete(args, "host")
	args["id"] = created.Entry.ID
	const old = "2000-01-01T00:00:00.000Z"
	forceOld := func() {
		t.Helper()
		if _, err := db.Exec("UPDATE knowledge SET updated_at=? WHERE id=?", old, created.Entry.ID); err != nil {
			t.Fatal(err)
		}
	}
	forceOld()
	identical := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
	created.Entry.UpdatedAt = old
	if !reflect.DeepEqual(identical.Entry, created.Entry) {
		t.Fatalf("identical replacement changed entry: %+v / %+v", identical, created)
	}
	for _, tc := range []struct {
		name   string
		change func()
	}{
		{"title", func() { args["title"] = "New title" }},
		{"body", func() { args["body"] = "New body" }},
		{"sources order/duplicates", func() { args["sources"] = []string{"same", "first", "same"} }},
		{"path", func() { args["path"] = "folder/other" }},
		{"area", func() { args["area"] = "responses" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forceOld()
			tc.change()
			output := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
			if output.Entry.ID != created.Entry.ID || output.Entry.UpdatedAt == old || output.Entry.Title != args["title"] ||
				output.Entry.Body != args["body"] || !reflect.DeepEqual(output.Entry.Sources, args["sources"]) ||
				output.Host.ID != hosts[0].ID || output.Host.ProjectID != hosts[0].ProjectID {
				t.Fatalf("replacement: %+v", output)
			}
			repeated := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
			if !reflect.DeepEqual(output, repeated) {
				t.Fatal("identical replacement changed timestamp")
			}
		})
	}
	// Разное представление сохранённого JSON — изменение по согласованному сравнению строк.
	sources, _ := json.MarshalIndent(args["sources"], "", " ")
	if _, err := db.Exec("UPDATE knowledge SET sources=?,updated_at=? WHERE id=?", string(sources), old, created.Entry.ID); err != nil {
		t.Fatal(err)
	}
	spelling := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
	if spelling.Entry.UpdatedAt == old || !reflect.DeepEqual(spelling.Entry.Sources, args["sources"]) {
		t.Fatal("sources JSON string comparison changed")
	}
	forceOld()
	delete(args, "area")
	delete(args, "path")
	args["host"] = "second"
	cleared := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
	if cleared.Host.Alias != "second" || cleared.Host.ProjectID != hosts[0].ProjectID || cleared.Entry.ID != created.Entry.ID ||
		cleared.Entry.Area != nil || cleared.Entry.Path != nil || cleared.Entry.UpdatedAt == old {
		t.Fatalf("omission did not clear association: %+v", cleared)
	}
	args["area"], args["path"] = nil, nil
	explicitNull := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
	if !reflect.DeepEqual(explicitNull.Entry, cleared.Entry) {
		t.Fatal("null and omission differ on replacement")
	}
	for _, alias := range []string{"first", "second"} {
		page := knowledgeResult(t, call(t, ctx, session, "knowledge_find", map[string]any{"host": alias, "id": created.Entry.ID}))
		if !reflect.DeepEqual(page.Entries, []localdb.KnowledgeEntry{cleared.Entry}) {
			t.Fatalf("shared project record: %+v", page)
		}
	}
	// Отсутствие id всегда создаёт новую запись, даже при совпадении title/body/sources.
	delete(args, "id")
	duplicate := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
	if duplicate.Entry.ID == created.Entry.ID || duplicate.Entry.Title != cleared.Entry.Title {
		t.Fatal("creation was silently upserted")
	}
	args["host"] = "foreign"
	foreign := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
	for _, tc := range []struct {
		host string
		id   int64
	}{{"foreign", created.Entry.ID}, {"first", foreign.Entry.ID}, {"first", math.MaxInt64}} {
		args["host"], args["id"] = tc.host, tc.id
		result := call(t, ctx, session, "knowledge_put", args)
		checkIndexError(t, result)
		if !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "knowledge not found:") {
			t.Fatalf("wrong missing/foreign error: %+v", result)
		}
	}
	after, err := localdb.GetSettings(ctx, db)
	if err != nil || !reflect.DeepEqual(settings, after) {
		t.Fatalf("settings changed: %+v %v", after, err)
	}
	for i, host := range hosts {
		page, err := localdb.FindIndex(ctx, db, host.ID, localdb.IndexFindOptions{})
		if err != nil || !reflect.DeepEqual(page.Entries, []localdb.IndexEntry{cards[i]}) {
			t.Fatalf("index changed: %+v %v", page, err)
		}
	}
	for _, tc := range []struct {
		project int64
		want    []localdb.KnowledgeEntry
	}{
		{hosts[0].ProjectID, []localdb.KnowledgeEntry{cleared.Entry, duplicate.Entry}},
		{hosts[2].ProjectID, []localdb.KnowledgeEntry{foreign.Entry}},
	} {
		page, err := localdb.FindKnowledge(ctx, db, tc.project, localdb.KnowledgeFindOptions{})
		if err != nil || !reflect.DeepEqual(page.Entries, tc.want) {
			t.Fatalf("error changed knowledge: %+v %v", page, err)
		}
	}
}

func TestKnowledgePutValidationIsAtomic(t *testing.T) {
	ctx, session, db, hosts := knowledgePutSession(t)
	original := seedKnowledge(t, ctx, db, hosts[0].ProjectID, localdb.KnowledgePut{Title: "Existing", Body: "Body", Sources: []string{"source"}})
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var tool *mcp.Tool
	for _, candidate := range listed.Tools {
		if candidate.Name == "knowledge_put" {
			tool = candidate
		}
	}
	if len(listed.Tools) != 2 || tool == nil {
		t.Fatalf("unexpected tools: %+v", listed)
	}
	if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.IdempotentHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
		t.Fatalf("annotations: %+v", tool.Annotations)
	}
	schema := resolvePublishedSchema(t, tool.InputSchema)
	baseline := func() map[string]any {
		return map[string]any{"host": "first", "title": "Title", "body": "Body", "sources": []string{"source"}}
	}
	invalid := []struct {
		field string
		value any
	}{
		{"host", nil}, {"host", ""}, {"host", " \u2003"}, {"host", 1},
		{"id", nil}, {"id", 0}, {"id", -1}, {"id", "1"}, {"id", 1.5},
		{"area", ""}, {"area", "Scenarios"}, {"area", 1}, {"path", 1}, {"path", ""}, {"path", "a"},
		{"title", nil}, {"title", ""}, {"title", " \u2003"}, {"title", 1}, {"title", strings.Repeat("🧪", 257)},
		{"body", nil}, {"body", ""}, {"body", " \u2003"}, {"body", true}, {"body", strings.Repeat("🧪", 8193)},
		{"sources", nil}, {"sources", "source"}, {"sources", []string{}}, {"sources", []any{1}}, {"sources", []any{nil}},
		{"sources", []string{""}}, {"sources", []string{" \u2003"}}, {"sources", []string{strings.Repeat("🧪", 8193)}},
		{"sources", []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}},
		{"projectId", hosts[0].ProjectID}, {"hostId", hosts[0].ID}, {"updatedAt", "2000-01-01T00:00:00.000Z"}, {"extra", true},
	}
	for _, replace := range []bool{false, true} {
		for _, tc := range invalid {
			args := baseline()
			if replace {
				args["id"] = original.ID
			}
			args[tc.field] = tc.value
			if err := schema.Validate(args); err == nil {
				t.Fatalf("published schema accepted: %v", args)
			}
			checkIndexError(t, call(t, ctx, session, "knowledge_put", args))
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := putKnowledge(ctx, nil, raw, schema); err == nil {
				t.Fatal("schema error reached host resolution")
			}
		}
		for _, field := range []string{"title", "body", "sources"} {
			args := baseline()
			if replace {
				args["id"] = original.ID
			}
			delete(args, field)
			checkIndexError(t, call(t, ctx, session, "knowledge_put", args))
		}
		for _, path := range []string{"/a", "a/", "a//b", "a/../b", "a/./b", "a\x00b"} {
			args := baseline()
			if replace {
				args["id"] = original.ID
			}
			args["area"], args["path"] = "responses", path
			checkIndexError(t, call(t, ctx, session, "knowledge_put", args))
		}
		args := baseline()
		if replace {
			args["id"] = original.ID
		}
		args["area"], args["path"] = nil, "file"
		checkIndexError(t, call(t, ctx, session, "knowledge_put", args))
		// Общую длину проверяет localdb; второе правило в адаптере не нужно.
		args = baseline()
		if replace {
			args["id"] = original.ID
		}
		args["sources"] = []string{strings.Repeat("🧪", 4096), strings.Repeat("🧪", 4097)}
		if err := schema.Validate(args); err != nil {
			t.Fatal(err)
		}
		checkIndexError(t, call(t, ctx, session, "knowledge_put", args))
	}
	for _, number := range []json.Number{"9223372036854775808", "1.00000000000000000000001", "-0.00000000000000000000001"} {
		args := baseline()
		args["id"] = number
		checkIndexError(t, call(t, ctx, session, "knowledge_put", args))
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := putKnowledge(ctx, nil, raw, schema); err == nil {
			t.Fatal("invalid exact id reached DB")
		}
	}
	for _, raw := range []string{"{", "[]", "null", "1", "\"text\"", "{}"} {
		if _, err := putKnowledge(ctx, nil, json.RawMessage(raw), schema); err == nil {
			t.Fatalf("invalid arguments accepted: %s", raw)
		}
	}
	if _, err := putKnowledge(ctx, nil, nil, schema); err == nil {
		t.Fatal("omitted required fields accepted")
	}
	args := baseline()
	args["host"] = "missing"
	checkIndexError(t, call(t, ctx, session, "knowledge_put", args))
	page, err := localdb.FindKnowledge(ctx, db, hosts[0].ProjectID, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(page.Entries, []localdb.KnowledgeEntry{original}) {
		t.Fatalf("invalid input changed DB: %+v %v", page, err)
	}
	empty, err := localdb.FindKnowledge(ctx, db, hosts[2].ProjectID, localdb.KnowledgeFindOptions{})
	if err != nil || len(empty.Entries) != 0 {
		t.Fatalf("invalid input wrote to another project: %+v %v", empty, err)
	}
	args = baseline()
	raw, _ := json.Marshal(args)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := putKnowledge(canceled, db, raw, schema); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	if _, err := db.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "knowledge_put", args))
	page, err = localdb.FindKnowledge(ctx, db, hosts[0].ProjectID, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(page.Entries, []localdb.KnowledgeEntry{original}) {
		t.Fatal("storage error changed notes")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "knowledge_put", args))
}

func TestKnowledgePutUnicodeBoundariesAndExactIntegers(t *testing.T) {
	ctx, session, db, hosts := knowledgePutSession(t)
	const large = int64(9007199254740993)
	if _, err := db.Exec("INSERT INTO projects(id,name) VALUES(?,?)", large, "Large"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO hosts(id,project_id,alias,base_url) VALUES(?,?,?,?)", large, large, "large", hosts[0].BaseURL); err != nil {
		t.Fatal(err)
	}
	seedKnowledge(t, ctx, db, large, localdb.KnowledgePut{Title: "Seed", Body: "Body", Sources: []string{"source"}})
	if _, err := db.Exec("UPDATE sqlite_sequence SET seq=? WHERE name='knowledge'", large-1); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"host": "large", "area": "responses", "path": strings.Repeat("folder/", 700) + "   /C:\\name%_",
		"title": strings.Repeat("🧪", 256), "body": strings.Repeat("🧪", 8192), "sources": []string{strings.Repeat("🧪", 4096), strings.Repeat("🧪", 4096)}}
	created := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
	if created.Host.ID != large || created.Host.ProjectID != large || created.Entry.ID != large ||
		created.Entry.Title != args["title"] || created.Entry.Body != args["body"] || created.Entry.Path == nil ||
		*created.Entry.Path != args["path"] || !reflect.DeepEqual(created.Entry.Sources, args["sources"]) {
		t.Fatal("large ID or Unicode fields lost precision/content")
	}
	for _, id := range []json.Number{"9007199254740993", "9007199254740993.0", "9007199254740993e0"} {
		args["id"] = id
		output := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
		if !reflect.DeepEqual(output, created) {
			t.Fatal("exact replacement rounded ID or changed identical data")
		}
	}
	if _, err := db.Exec("UPDATE knowledge SET id=? WHERE id=?", int64(math.MaxInt64), large); err != nil {
		t.Fatal(err)
	}
	args["id"] = json.Number("9223372036854775807")
	output := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", args))
	if output.Entry.ID != math.MaxInt64 {
		t.Fatalf("MaxInt64 rounded: %+v", output)
	}
	page := knowledgeResult(t, call(t, ctx, session, "knowledge_find", map[string]any{"host": "large", "id": int64(math.MaxInt64)}))
	if !reflect.DeepEqual(page.Entries, []localdb.KnowledgeEntry{output.Entry}) {
		t.Fatal("exact put/find mismatch")
	}
}
