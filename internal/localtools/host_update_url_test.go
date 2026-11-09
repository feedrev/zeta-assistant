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

func hostURLSession(t *testing.T) (context.Context, *mcp.ClientSession, *sql.DB, []localdb.Host) {
	t.Helper()
	ctx, session, db := toolSession(t, RegisterHostUpdateURL)
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(500)
	}))
	t.Cleanup(func() {
		endpoint.Close()
		if requests.Load() != 0 {
			t.Errorf("host URL update contacted HTTP %d times", requests.Load())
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

func hostURLResult(t *testing.T, result *mcp.CallToolResult) hostUpdateURLOutput {
	t.Helper()
	successJSON(t, result)
	raw := []byte(result.Content[0].(*mcp.TextContent).Text)
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if err := resolvePublishedSchema(t, mustLoadSchema("host_update_url.output.json")).Validate(value); err != nil {
		t.Fatalf("URL output schema: %v; %s", err, raw)
	}
	var output hostUpdateURLOutput
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatal(err)
	}
	return output
}

func TestHostUpdateURLMCPPreservesContextAndData(t *testing.T) {
	ctx, session, db, hosts := hostURLSession(t)
	secondURL := hosts[1].BaseURL + "/"
	second := hostURLResult(t, call(t, ctx, session, "host_update_url", map[string]any{"alias": "second", "baseUrl": secondURL}))
	if second.Host.ID != hosts[1].ID || second.Host.BaseURL != secondURL {
		t.Fatalf("explicit host update: %+v", second)
	}
	settings, err := localdb.GetSettings(ctx, db)
	if err != nil || settings.CurrentHost != nil {
		t.Fatal("URL change selected a host")
	}
	before, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias, UsernameSet: true, Username: new("user")})
	if err != nil {
		t.Fatal(err)
	}
	card := seedIndex(t, ctx, db, hosts[0].ID, localdb.IndexPut{Area: "responses", Path: "hint", Kind: "file", SummarySet: true, Summary: new("hint")})
	note := seedKnowledge(t, ctx, db, hosts[0].ProjectID, localdb.KnowledgePut{Title: "Historical", Body: "Body", Sources: []string{"host=first; baseUrl=" + hosts[0].BaseURL, "same", "same"}})
	foreign := seedKnowledge(t, ctx, db, hosts[2].ProjectID, localdb.KnowledgePut{Title: "Other project", Body: "Body", Sources: []string{"historical source"}})
	newURL := strings.TrimSuffix(hosts[0].BaseURL, "/__zeta/api") + "/proxy/%61/__admin/zeta/api/"
	expected := *before.CurrentHost
	expected.BaseURL = newURL
	for range 2 {
		output := hostURLResult(t, call(t, ctx, session, "host_update_url", map[string]any{"alias": "first", "baseUrl": newURL}))
		if !reflect.DeepEqual(output.Host, expected) {
			t.Fatalf("current/repeated URL update: %+v", output)
		}
	}
	checkIndexError(t, call(t, ctx, session, "host_update_url", map[string]any{"baseUrl": newURL}))
	missing := call(t, ctx, session, "host_update_url", map[string]any{"alias": "missing", "baseUrl": newURL})
	checkIndexError(t, missing)
	if !strings.Contains(missing.Content[0].(*mcp.TextContent).Text, "host not found:") {
		t.Fatal("unknown alias error lost")
	}
	expectedSettings := before
	expectedSettings.CurrentHost = new(expected)
	after, err := localdb.GetSettings(ctx, db)
	if err != nil || !reflect.DeepEqual(after, expectedSettings) {
		t.Fatalf("selection/profile changed: %+v %v", after, err)
	}
	peer, err := localdb.ResolveHost(ctx, db, new("second"))
	if err != nil || !reflect.DeepEqual(peer, second.Host) {
		t.Fatal("another registration changed")
	}
	index, err := localdb.FindIndex(ctx, db, hosts[0].ID, localdb.IndexFindOptions{})
	if err != nil || !reflect.DeepEqual(index.Entries, []localdb.IndexEntry{card}) {
		t.Fatalf("index changed: %+v %v", index, err)
	}
	for _, tc := range []struct {
		project int64
		entry   localdb.KnowledgeEntry
	}{{hosts[0].ProjectID, note}, {hosts[2].ProjectID, foreign}} {
		page, err := localdb.FindKnowledge(ctx, db, tc.project, localdb.KnowledgeFindOptions{})
		if err != nil || !reflect.DeepEqual(page.Entries, []localdb.KnowledgeEntry{tc.entry}) {
			t.Fatalf("knowledge/sources changed: %+v %v", page, err)
		}
	}
}

func TestHostUpdateURLSchemasErrorsAndExactIDs(t *testing.T) {
	ctx, session, db, hosts := hostURLSession(t)
	listed, err := session.ListTools(ctx, nil)
	if err != nil || len(listed.Tools) != 1 || listed.Tools[0].Name != "host_update_url" {
		t.Fatalf("registered tool: %+v %v", listed, err)
	}
	tool := listed.Tools[0]
	if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint ||
		tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint ||
		tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
		t.Fatalf("annotations: %+v", tool.Annotations)
	}
	input := resolvePublishedSchema(t, tool.InputSchema)
	outputSchema := resolvePublishedSchema(t, tool.OutputSchema)
	for _, args := range []map[string]any{
		{}, {"alias": "first"}, {"baseUrl": hosts[0].BaseURL},
		{"alias": nil, "baseUrl": hosts[0].BaseURL}, {"alias": 1, "baseUrl": hosts[0].BaseURL},
		{"alias": "first", "baseUrl": nil}, {"alias": "first", "baseUrl": 1},
		{"alias": "first", "baseUrl": hosts[0].BaseURL, "host": "first"},
		{"alias": "first", "baseUrl": hosts[0].BaseURL, "projectId": hosts[0].ProjectID},
		{"alias": "first", "baseUrl": hosts[0].BaseURL, "current": true},
		{"alias": "first", "baseUrl": hosts[0].BaseURL, "extra": true},
	} {
		if err := input.Validate(args); err == nil {
			t.Fatalf("input schema accepted %v", args)
		}
		checkIndexError(t, call(t, ctx, session, "host_update_url", args))
		raw, _ := json.Marshal(args)
		if _, err := updateHostURL(ctx, nil, raw, input); err == nil {
			t.Fatal("invalid input reached storage")
		}
	}
	for _, args := range []map[string]any{
		{"alias": "", "baseUrl": hosts[0].BaseURL}, {"alias": " \u2003", "baseUrl": hosts[0].BaseURL},
		{"alias": "first", "baseUrl": ""}, {"alias": "first", "baseUrl": "ftp://example.test/__zeta/api"},
		{"alias": "first", "baseUrl": "https://example.test/__zeta/api?"},
		{"alias": "first", "baseUrl": "https://example.test:65536/__zeta/api"},
		{"alias": "first", "baseUrl": "https://example.test"},
	} {
		checkIndexError(t, call(t, ctx, session, "host_update_url", args))
	}
	for _, raw := range []json.RawMessage{nil, {}, json.RawMessage("{"), json.RawMessage("null"), json.RawMessage("[]"), json.RawMessage("1")} {
		if _, err := updateHostURL(ctx, nil, raw, input); err == nil {
			t.Fatalf("invalid root accepted: %s", raw)
		}
	}
	const large = int64(9007199254740993)
	if _, err := db.Exec("INSERT INTO projects(id,name) VALUES(?,?)", large, "Large"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO hosts(id,project_id,alias,base_url) VALUES(?,?,?,?)", int64(math.MaxInt64), large, "large", hosts[0].BaseURL); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"alias": "large", "baseUrl": hosts[0].BaseURL + "/"}
	result := call(t, ctx, session, "host_update_url", args)
	output := hostURLResult(t, result)
	if output.Host.ID != math.MaxInt64 || output.Host.ProjectID != large || output.Host.BaseURL != args["baseUrl"] {
		t.Fatalf("rounded IDs: %+v", output)
	}
	baseline := successJSON(t, result)
	clone := func() map[string]any {
		var value map[string]any
		if err := json.Unmarshal(baseline, &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	for _, field := range []string{"id", "alias", "baseUrl", "projectId", "projectName"} {
		value := clone()
		delete(value["host"].(map[string]any), field)
		if err := outputSchema.Validate(value); err == nil {
			t.Fatalf("missing output field accepted: %s", field)
		}
	}
	for _, mutate := range []func(map[string]any){
		func(v map[string]any) { delete(v, "host") },
		func(v map[string]any) { v["host"] = nil },
		func(v map[string]any) { v["extra"] = true },
		func(v map[string]any) { v["host"].(map[string]any)["current"] = false },
	} {
		value := clone()
		mutate(value)
		if err := outputSchema.Validate(value); err == nil {
			t.Fatalf("invalid output accepted: %v", value)
		}
	}
	raw, _ := json.Marshal(args)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := updateHostURL(canceled, db, raw, input); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	if _, err := db.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	args["baseUrl"] = hosts[0].BaseURL
	checkIndexError(t, call(t, ctx, session, "host_update_url", args))
	retained, err := localdb.ResolveHost(ctx, db, new("large"))
	if err != nil || !reflect.DeepEqual(retained, output.Host) {
		t.Fatalf("SQLite failure changed host: %+v %v", retained, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkIndexError(t, call(t, ctx, session, "host_update_url", args))
}
