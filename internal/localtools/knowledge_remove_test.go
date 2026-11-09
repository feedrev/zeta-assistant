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

func knowledgeRemoveSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB, []localdb.Host) {
	t.Helper()
	ctx, session, db := toolSession(t, func(server *mcp.Server, db *sql.DB) {
		RegisterKnowledgeFind(server, db)
		RegisterKnowledgePut(server, db)
		RegisterKnowledgeRemove(server, db)
	})
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(500)
	}))
	t.Cleanup(func() {
		endpoint.Close()
		if requests.Load() != 0 {
			t.Errorf("knowledge remove contacted HTTP %d times", requests.Load())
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

func knowledgeRemoveResult(t *testing.T, result *mcp.CallToolResult) knowledgeRemoveOutput {
	t.Helper()
	successJSON(t, result)
	raw := []byte(result.Content[0].(*mcp.TextContent).Text)
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if err := resolvePublishedSchema(t, mustLoadSchema("knowledge_remove.output.json")).Validate(value); err != nil {
		t.Fatalf("remove output schema: %v; %s", err, raw)
	}
	var output knowledgeRemoveOutput
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatal(err)
	}
	return output
}

func TestKnowledgeRemoveMCPCycleAndIsolation(t *testing.T) {
	ctx, session, db, hosts := knowledgeRemoveSession(t)
	noCurrent := call(t, ctx, session, "knowledge_remove", map[string]any{"id": 1})
	checkIndexError(t, noCurrent)
	if !strings.Contains(noCurrent.Content[0].(*mcp.TextContent).Text, "no current host selected") {
		t.Fatal("context error lost")
	}
	absent := knowledgeRemoveResult(t, call(t, ctx, session, "knowledge_remove", map[string]any{"host": "second", "id": 99}))
	if absent.Removed || absent.Host.ID != hosts[1].ID {
		t.Fatalf("explicit missing ID: %+v", absent)
	}
	settings, err := localdb.GetSettings(ctx, db)
	if err != nil || settings.CurrentHost != nil {
		t.Fatalf("explicit host changed selection: %+v %v", settings, err)
	}
	beforeSettings, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias, UsernameSet: true, Username: new("user")})
	if err != nil {
		t.Fatal(err)
	}
	var cards []localdb.IndexEntry
	for _, host := range hosts {
		cards = append(cards, seedIndex(t, ctx, db, host.ID, localdb.IndexPut{Area: "scenarios", Path: "resource", Kind: "file", SummarySet: true, Summary: new("hint")}))
	}
	input := map[string]any{"title": "Same title", "body": "Original body", "sources": []string{"host=first; historical", "same", "same"}, "area": "scenarios", "path": "resource"}
	target := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", input)).Entry
	retained := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", input)).Entry
	projectNote := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", map[string]any{"title": "Project note", "body": "Body", "sources": []string{"source"}})).Entry
	input["host"] = "foreign"
	foreign := knowledgePutResult(t, call(t, ctx, session, "knowledge_put", input)).Entry
	before := knowledgeResult(t, call(t, ctx, session, "knowledge_find", map[string]any{"id": target.ID}))
	if !reflect.DeepEqual(before.Entries, []localdb.KnowledgeEntry{target}) {
		t.Fatal("put/find mismatch")
	}
	for _, tc := range []struct {
		host string
		id   int64
	}{{"foreign", target.ID}, {"first", foreign.ID}, {"first", math.MaxInt64}} {
		output := knowledgeRemoveResult(t, call(t, ctx, session, "knowledge_remove", map[string]any{"host": tc.host, "id": tc.id}))
		if output.Removed || output.Host.Alias != tc.host {
			t.Fatalf("foreign/missing removal: %+v", output)
		}
	}
	unknown := call(t, ctx, session, "knowledge_remove", map[string]any{"host": "missing", "id": target.ID})
	checkIndexError(t, unknown)
	if !strings.Contains(unknown.Content[0].(*mcp.TextContent).Text, "host not found") {
		t.Fatal("unknown host fell back")
	}
	for _, want := range []bool{true, false} {
		output := knowledgeRemoveResult(t, call(t, ctx, session, "knowledge_remove", map[string]any{"host": "second", "id": target.ID}))
		expectedHost := localdb.HostContext{ID: hosts[1].ID, Alias: hosts[1].Alias, BaseURL: hosts[1].BaseURL, ProjectID: hosts[1].ProjectID, ProjectName: hosts[1].ProjectName}
		if output.Removed != want || !reflect.DeepEqual(output.Host, expectedHost) {
			t.Fatalf("delete/repeat: %+v; want %v", output, want)
		}
	}
	empty := knowledgeResult(t, call(t, ctx, session, "knowledge_find", map[string]any{"id": target.ID}))
	if len(empty.Entries) != 0 || empty.HasMore {
		t.Fatalf("remove/find mismatch: %+v", empty)
	}
	for _, tc := range []struct {
		alias string
		want  []localdb.KnowledgeEntry
	}{
		{"first", []localdb.KnowledgeEntry{retained, projectNote}},
		{"second", []localdb.KnowledgeEntry{retained, projectNote}},
		{"foreign", []localdb.KnowledgeEntry{foreign}},
	} {
		page := knowledgeResult(t, call(t, ctx, session, "knowledge_find", map[string]any{"host": tc.alias}))
		if !reflect.DeepEqual(page.Entries, tc.want) {
			t.Fatalf("other knowledge changed: %+v", page)
		}
	}
	current := knowledgeRemoveResult(t, call(t, ctx, session, "knowledge_remove", map[string]any{"id": retained.ID}))
	if !current.Removed || current.Host.ID != hosts[0].ID {
		t.Fatalf("current host removal: %+v", current)
	}
	afterSettings, err := localdb.GetSettings(ctx, db)
	if err != nil || !reflect.DeepEqual(beforeSettings, afterSettings) {
		t.Fatalf("settings changed: %+v %v", afterSettings, err)
	}
	for i, host := range hosts {
		page, err := localdb.FindIndex(ctx, db, host.ID, localdb.IndexFindOptions{})
		if err != nil || !reflect.DeepEqual(page.Entries, []localdb.IndexEntry{cards[i]}) {
			t.Fatalf("index changed: %+v %v", page, err)
		}
	}
	page, err := localdb.FindKnowledge(ctx, db, hosts[0].ProjectID, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(page.Entries, []localdb.KnowledgeEntry{projectNote}) {
		t.Fatalf("unrelated project note changed: %+v %v", page, err)
	}
}

func TestKnowledgeRemoveExactIntegers(t *testing.T) {
	ctx, session, db, hosts := knowledgeRemoveSession(t)
	const large = int64(9007199254740993)
	if _, err := db.Exec("INSERT INTO projects(id,name) VALUES(?,?)", large, "Large"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO hosts(id,project_id,alias,base_url) VALUES(?,?,?,?)", large, large, "large", hosts[0].BaseURL); err != nil {
		t.Fatal(err)
	}
	var notes []localdb.KnowledgeEntry
	for _, id := range []int64{large - 1, large, math.MaxInt64} {
		entry := seedKnowledge(t, ctx, db, large, localdb.KnowledgePut{Title: "Note", Body: "Body", Sources: []string{"source"}})
		if _, err := db.Exec("UPDATE knowledge SET id=? WHERE id=?", id, entry.ID); err != nil {
			t.Fatal(err)
		}
		entry.ID = id
		notes = append(notes, entry)
	}
	for _, id := range []json.Number{"9007199254740993", "9223372036854775807"} {
		for _, want := range []bool{true, false} {
			output := knowledgeRemoveResult(t, call(t, ctx, session, "knowledge_remove", map[string]any{"host": "large", "id": id}))
			if output.Removed != want || output.Host.ID != large || output.Host.ProjectID != large {
				t.Fatalf("rounded ID: %+v", output)
			}
		}
	}
	// Округление 2^53+1 вниз удалило бы соседнюю запись.
	page, err := localdb.FindKnowledge(ctx, db, large, localdb.KnowledgeFindOptions{})
	if err != nil || !reflect.DeepEqual(page.Entries, notes[:1]) {
		t.Fatalf("neighbor deleted by rounding: %+v %v", page, err)
	}
	output := knowledgeRemoveResult(t, call(t, ctx, session, "knowledge_remove", map[string]any{"host": "large", "id": json.Number("9007199254740992.0")}))
	if !output.Removed {
		t.Fatal("integral decimal spelling rejected")
	}
}

func TestKnowledgeRemoveSchemasValidationAndErrors(t *testing.T) {
	ctx, session, db, hosts := knowledgeRemoveSession(t)
	target := seedKnowledge(t, ctx, db, hosts[0].ProjectID, localdb.KnowledgePut{Title: "Target", Body: "Body", Sources: []string{"source"}})
	foreign := seedKnowledge(t, ctx, db, hosts[2].ProjectID, localdb.KnowledgePut{Title: "Foreign", Body: "Body", Sources: []string{"source"}})
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var tool *mcp.Tool
	for _, candidate := range listed.Tools {
		if candidate.Name == "knowledge_remove" {
			tool = candidate
		}
	}
	if len(listed.Tools) != 3 || tool == nil {
		t.Fatalf("unexpected tools: %+v", listed)
	}
	if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint ||
		tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint ||
		tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
		t.Fatalf("annotations: %+v", tool.Annotations)
	}
	schema := resolvePublishedSchema(t, tool.InputSchema)
	outputSchema := resolvePublishedSchema(t, tool.OutputSchema)
	for _, args := range []map[string]any{
		{}, {"id": nil}, {"id": 0}, {"id": -1}, {"id": 1.5}, {"id": "1"}, {"id": true}, {"id": []any{1}},
		{"host": nil, "id": 1}, {"host": 1, "id": 1}, {"host": "", "id": 1}, {"host": " \u2003", "id": 1},
		{"id": 1, "q": "all"}, {"id": 1, "area": "scenarios"}, {"id": 1, "path": "resource"},
		{"id": 1, "projectId": hosts[0].ProjectID}, {"id": 1, "hostId": hosts[0].ID}, {"id": 1, "extra": true},
	} {
		if err := schema.Validate(args); err == nil {
			t.Fatalf("input schema accepted %v", args)
		}
		if _, hasHost := args["host"]; !hasHost {
			args["host"] = "first"
		}
		raw, _ := json.Marshal(args)
		if _, err := removeKnowledge(ctx, nil, raw, schema); err == nil {
			t.Fatal("invalid input reached host resolution")
		}
		checkIndexError(t, call(t, ctx, session, "knowledge_remove", args))
	}
	for _, id := range []json.Number{"1.00000000000000000000001", "9007199254740993.1", "9223372036854775808", "-0.00000000000000000000001"} {
		args := map[string]any{"host": "first", "id": id}
		checkIndexError(t, call(t, ctx, session, "knowledge_remove", args))
		raw, _ := json.Marshal(args)
		if _, err := removeKnowledge(ctx, nil, raw, schema); err == nil {
			t.Fatal("invalid exact integer reached DB")
		}
	}
	for _, raw := range []json.RawMessage{nil, {}, json.RawMessage("{}"), json.RawMessage("{"), json.RawMessage("null"), json.RawMessage("[]"), json.RawMessage("1"), json.RawMessage("\"text\"")} {
		if _, err := removeKnowledge(ctx, nil, raw, schema); err == nil {
			t.Fatalf("invalid root/missing ID accepted: %s", raw)
		}
	}
	checkIndexError(t, call(t, ctx, session, "knowledge_remove", map[string]any{"host": "missing", "id": target.ID}))
	baseline := successJSON(t, call(t, ctx, session, "knowledge_remove", map[string]any{"host": "first", "id": 999}))
	clone := func() map[string]any {
		var value map[string]any
		if err := json.Unmarshal(baseline, &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	for _, mutate := range []func(map[string]any){
		func(v map[string]any) { delete(v, "host") },
		func(v map[string]any) { delete(v, "removed") },
		func(v map[string]any) { v["removed"] = nil },
		func(v map[string]any) { v["removed"] = "false" },
		func(v map[string]any) { v["extra"] = true },
		func(v map[string]any) { v["host"].(map[string]any)["extra"] = true },
		func(v map[string]any) { delete(v["host"].(map[string]any), "projectId") },
	} {
		value := clone()
		mutate(value)
		if err := outputSchema.Validate(value); err == nil {
			t.Fatalf("output schema accepted %v", value)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	raw := json.RawMessage("{\"host\":\"first\",\"id\":1}")
	if _, err := removeKnowledge(canceled, db, raw, schema); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	if _, err := db.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	failed := call(t, ctx, session, "knowledge_remove", map[string]any{"host": "first", "id": target.ID})
	checkIndexError(t, failed)
	if !strings.Contains(failed.Content[0].(*mcp.TextContent).Text, "remove knowledge") {
		t.Fatal("SQLite DELETE error lost")
	}
	for _, tc := range []struct {
		project int64
		note    localdb.KnowledgeEntry
	}{{hosts[0].ProjectID, target}, {hosts[2].ProjectID, foreign}} {
		page, err := localdb.FindKnowledge(ctx, db, tc.project, localdb.KnowledgeFindOptions{})
		if err != nil || !reflect.DeepEqual(page.Entries, []localdb.KnowledgeEntry{tc.note}) {
			t.Fatalf("error changed knowledge: %+v %v", page, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "knowledge_remove", map[string]any{"host": "first", "id": target.ID}))
}
