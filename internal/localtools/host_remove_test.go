package localtools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"zeta-assistant/internal/localdb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func hostRemoveSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB, []localdb.Host) {
	t.Helper()
	ctx, session, db := toolSession(t, RegisterHostRemove)
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(500)
	}))
	t.Cleanup(func() {
		endpoint.Close()
		if requests.Load() != 0 {
			t.Errorf("host removal contacted HTTP %d times", requests.Load())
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

func hostRemoveResult(t *testing.T, result *mcp.CallToolResult) localdb.HostRemoval {
	t.Helper()
	successJSON(t, result)
	raw := []byte(result.Content[0].(*mcp.TextContent).Text)
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if err := resolvePublishedSchema(t, mustLoadSchema("host_remove.output.json")).Validate(value); err != nil {
		t.Fatalf("host remove output schema: %v; %s", err, raw)
	}
	var output localdb.HostRemoval
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatal(err)
	}
	return output
}

func TestHostRemoveMCPModesAndPreservation(t *testing.T) {
	ctx, session, db, hosts := hostRemoveSession(t)
	note := seedKnowledge(t, ctx, db, hosts[0].ProjectID, localdb.KnowledgePut{Title: "Shared", Body: "Body", Sources: []string{"host=first; " + hosts[0].BaseURL, "same", "same"}})
	foreign := seedKnowledge(t, ctx, db, hosts[2].ProjectID, localdb.KnowledgePut{Title: "Other", Body: "Body", Sources: []string{"historical source"}})
	clean := hostRemoveResult(t, call(t, ctx, session, "host_remove", map[string]any{"alias": "second"}))
	if clean != (localdb.HostRemoval{RemovedHosts: 1}) {
		t.Fatalf("default removal: %+v", clean)
	}
	repeated := call(t, ctx, session, "host_remove", map[string]any{"alias": "second"})
	checkIndexError(t, repeated)
	if !strings.Contains(repeated.Content[0].(*mcp.TextContent).Text, "host not found:") {
		t.Fatal("repeat did not return host not found")
	}
	before, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias, UsernameSet: true, Username: new("user")})
	if err != nil {
		t.Fatal(err)
	}
	for _, area := range []string{"responses", "scenarios"} {
		seedIndex(t, ctx, db, hosts[0].ID, localdb.IndexPut{Area: area, Path: "resource", Kind: "file"})
	}
	otherCard := seedIndex(t, ctx, db, hosts[2].ID, localdb.IndexPut{Area: "responses", Path: "keep", Kind: "file"})
	for _, tc := range []struct{ alias, text string }{{"first", "host is current:"}, {"foreign", "host has resource index entries:"}, {"missing", "host not found:"}} {
		result := call(t, ctx, session, "host_remove", map[string]any{"alias": tc.alias, "purgeLocal": false})
		checkIndexError(t, result)
		if !strings.Contains(result.Content[0].(*mcp.TextContent).Text, tc.text) {
			t.Fatalf("wrong guard/priority: %+v", result)
		}
	}
	removed := hostRemoveResult(t, call(t, ctx, session, "host_remove", map[string]any{"alias": "first", "purgeLocal": true}))
	if removed != (localdb.HostRemoval{RemovedHosts: 1, RemovedIndexEntries: 2, CurrentHostCleared: true}) {
		t.Fatalf("purge result: %+v", removed)
	}
	expected := before
	expected.CurrentHost = nil
	settings, err := localdb.GetSettings(ctx, db)
	if err != nil || !reflect.DeepEqual(settings, expected) {
		t.Fatalf("profile/selection changed: %+v %v", settings, err)
	}
	remaining, err := localdb.ListHosts(ctx, db)
	if err != nil || !reflect.DeepEqual(remaining, []localdb.Host{hosts[2]}) {
		t.Fatalf("other registration changed: %+v %v", remaining, err)
	}
	index, err := localdb.FindIndex(ctx, db, hosts[2].ID, localdb.IndexFindOptions{})
	if err != nil || !reflect.DeepEqual(index.Entries, []localdb.IndexEntry{otherCard}) {
		t.Fatalf("other index changed: %+v %v", index, err)
	}
	other := hostRemoveResult(t, call(t, ctx, session, "host_remove", map[string]any{"alias": "foreign", "purgeLocal": true}))
	if other != (localdb.HostRemoval{RemovedHosts: 1, RemovedIndexEntries: 1}) {
		t.Fatalf("unselected purge cleared selection: %+v", other)
	}
	for _, tc := range []struct {
		project int64
		note    localdb.KnowledgeEntry
	}{{hosts[0].ProjectID, note}, {hosts[2].ProjectID, foreign}} {
		page, err := localdb.FindKnowledge(ctx, db, tc.project, localdb.KnowledgeFindOptions{})
		if err != nil || !reflect.DeepEqual(page.Entries, []localdb.KnowledgeEntry{tc.note}) {
			t.Fatalf("last-host knowledge/sources lost: %+v %v", page, err)
		}
	}
	var projects int
	if err := db.QueryRow("SELECT count(*) FROM projects").Scan(&projects); err != nil || projects != 2 {
		t.Fatalf("projects lost: %d %v", projects, err)
	}
}

func TestHostRemoveMCPValidationSchemasAndErrors(t *testing.T) {
	ctx, session, db, hosts := hostRemoveSession(t)
	listed, err := session.ListTools(ctx, nil)
	if err != nil || len(listed.Tools) != 1 || listed.Tools[0].Name != "host_remove" {
		t.Fatalf("registered tool: %+v %v", listed, err)
	}
	tool := listed.Tools[0]
	if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint ||
		tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint ||
		tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
		t.Fatalf("annotations: %+v", tool.Annotations)
	}
	input := resolvePublishedSchema(t, tool.InputSchema)
	output := resolvePublishedSchema(t, tool.OutputSchema)
	for _, args := range []map[string]any{
		{}, {"alias": nil}, {"alias": 1}, {"alias": ""}, {"alias": "first", "purgeLocal": nil},
		{"alias": "first", "purgeLocal": "true"}, {"alias": "first", "purgeLocal": 1}, {"alias": "first", "purgeLocal": []any{}},
		{"alias": "first", "host": "first"}, {"alias": "first", "projectId": 1}, {"alias": "first", "extra": true},
	} {
		if err := input.Validate(args); err == nil {
			t.Fatalf("input schema accepted %v", args)
		}
		checkIndexError(t, call(t, ctx, session, "host_remove", args))
		raw, _ := json.Marshal(args)
		if _, err := removeHost(ctx, nil, raw, input); err == nil {
			t.Fatal("invalid input reached storage")
		}
	}
	checkIndexError(t, call(t, ctx, session, "host_remove", map[string]any{"alias": " \u2003"}))
	for _, raw := range []json.RawMessage{nil, {}, json.RawMessage("{"), json.RawMessage("null"), json.RawMessage("[]"), json.RawMessage("1")} {
		if _, err := removeHost(ctx, nil, raw, input); err == nil {
			t.Fatalf("invalid root/required fields accepted: %s", raw)
		}
	}
	valid := map[string]any{"removedHosts": 1, "removedIndexEntries": 0, "currentHostCleared": false}
	if err := output.Validate(valid); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"removedHosts", "removedIndexEntries", "currentHostCleared", "extra"} {
		clone := map[string]any{"removedHosts": 1, "removedIndexEntries": 0, "currentHostCleared": false}
		if field == "extra" {
			clone[field] = true
		} else {
			delete(clone, field)
		}
		if err := output.Validate(clone); err == nil {
			t.Fatalf("output field constraint lost: %s", field)
		}
	}
	for _, change := range []struct {
		field string
		value any
	}{
		{"removedHosts", 0}, {"removedHosts", 2}, {"removedHosts", nil},
		{"removedIndexEntries", -1}, {"removedIndexEntries", 1.5}, {"removedIndexEntries", "0"},
		{"currentHostCleared", nil}, {"currentHostCleared", "false"},
	} {
		clone := map[string]any{"removedHosts": 1, "removedIndexEntries": 0, "currentHostCleared": false}
		clone[change.field] = change.value
		if err := output.Validate(clone); err == nil {
			t.Fatalf("invalid output accepted: %v", clone)
		}
	}
	card := seedIndex(t, ctx, db, hosts[0].ID, localdb.IndexPut{Area: "responses", Path: "keep", Kind: "file"})
	before, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias, UsernameSet: true, Username: new("user")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TEMP TRIGGER fail_host_removal BEFORE DELETE ON hosts BEGIN SELECT RAISE(ABORT, 'MCP removal failed'); END"); err != nil {
		t.Fatal(err)
	}
	failed := call(t, ctx, session, "host_remove", map[string]any{"alias": "first", "purgeLocal": true})
	checkIndexError(t, failed)
	if !strings.Contains(failed.Content[0].(*mcp.TextContent).Text, "MCP removal failed") {
		t.Fatal("SQLite error hidden")
	}
	after, err := localdb.GetSettings(ctx, db)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("MCP failure did not restore selection/profile")
	}
	index, err := localdb.FindIndex(ctx, db, hosts[0].ID, localdb.IndexFindOptions{})
	if err != nil || !reflect.DeepEqual(index.Entries, []localdb.IndexEntry{card}) {
		t.Fatal("MCP failure did not restore index")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := removeHost(canceled, db, json.RawMessage("{\"alias\":\"first\",\"purgeLocal\":true}"), input); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "host_remove", map[string]any{"alias": "first", "purgeLocal": true}))
}
