package localtools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"zeta-assistant/internal/config"
)

func hostRemoveSession(t *testing.T) (context.Context, *mcp.ClientSession, *config.Store, []config.HostInfo) {
	t.Helper()
	ctx, session, store := configToolSession(t, RegisterHostRemove)
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	t.Cleanup(func() {
		endpoint.Close()
		if requests.Load() != 0 {
			t.Errorf("removal called HTTP %d times", requests.Load())
		}
	})
	var hosts []config.HostInfo
	for _, name := range []string{"First", "Second"} {
		project, err := store.CreateProject(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		host, err := store.AddHost(ctx, strings.ToLower(name), endpoint.URL+"/__zeta/api", project.ID)
		if err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, host)
	}
	return ctx, session, store, hosts
}

func hostRemoveResult(t *testing.T, result *mcp.CallToolResult) config.HostRemoval {
	t.Helper()
	successJSON(t, result)
	raw := []byte(result.Content[0].(*mcp.TextContent).Text)
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if err := resolvePublishedSchema(t, mustLoadSchema("host_remove.output.json")).Validate(value); err != nil {
		t.Fatal(err)
	}
	if len(value.(map[string]any)) != 2 {
		t.Fatalf("unexpected removal fields: %s", raw)
	}
	var got config.HostRemoval
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestHostRemoveMCPCurrentAndConfigPreservation(t *testing.T) {
	ctx, session, store, hosts := hostRemoveSession(t)
	before, err := store.UpdateSettings(ctx, config.SettingsUpdate{UsernameSet: true, Username: new("user"), CurrentHostSet: true, CurrentHost: &hosts[0].Alias})
	if err != nil {
		t.Fatal(err)
	}
	removed := hostRemoveResult(t, call(t, ctx, session, "host_remove", map[string]any{"alias": hosts[0].Alias}))
	if removed != (config.HostRemoval{RemovedHosts: 1, CurrentHostCleared: true}) {
		t.Fatalf("current removal: %+v", removed)
	}
	before.CurrentHost = nil
	after, err := store.GetSettings(ctx)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("settings changed: %+v %v", after, err)
	}
	remaining, err := store.ListHosts(ctx)
	if err != nil || !reflect.DeepEqual(remaining, hosts[1:]) {
		t.Fatalf("remaining hosts: %+v %v", remaining, err)
	}
	projects, err := store.ListProjects(ctx)
	if err != nil || len(projects.Projects) != 2 {
		t.Fatalf("projects changed: %+v %v", projects, err)
	}
	repeated := call(t, ctx, session, "host_remove", map[string]any{"alias": hosts[0].Alias})
	checkLocalError(t, repeated)
	if !strings.Contains(repeated.Content[0].(*mcp.TextContent).Text, "host not found:") {
		t.Fatal("missing alias error lost")
	}
	if got := hostRemoveResult(t, call(t, ctx, session, "host_remove", map[string]any{"alias": hosts[1].Alias})); got != (config.HostRemoval{RemovedHosts: 1}) {
		t.Fatalf("unselected removal: %+v", got)
	}
}

func TestHostRemoveMCPValidationSchemasAndErrors(t *testing.T) {
	ctx, session, store, hosts := hostRemoveSession(t)
	listed, err := session.ListTools(ctx, nil)
	if err != nil || len(listed.Tools) != 1 {
		t.Fatalf("tools: %+v %v", listed, err)
	}
	tool := listed.Tools[0]
	if tool.Name != "host_remove" || tool.Annotations == nil || tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
		t.Fatalf("tool contract: %+v", tool)
	}
	input := resolvePublishedSchema(t, tool.InputSchema)
	output := resolvePublishedSchema(t, tool.OutputSchema)
	if err := input.Validate(map[string]any{"alias": "first"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{
		{}, {"alias": nil}, {"alias": 1}, {"alias": ""},
		{"alias": "first", "purgeLocal": true}, {"alias": "first", "purgeLocal": false}, {"alias": "first", "purgeLocal": nil},
		{"alias": "first", "host": "first"}, {"alias": "first", "projectId": 1}, {"alias": "first", "extra": true},
	} {
		if err := input.Validate(args); err == nil {
			t.Fatalf("schema accepted %v", args)
		}
		checkLocalError(t, call(t, ctx, session, "host_remove", args))
		raw, _ := json.Marshal(args)
		if _, err := removeHost(ctx, nil, raw, input); err == nil {
			t.Fatal("invalid arguments reached storage")
		}
	}
	checkLocalError(t, call(t, ctx, session, "host_remove", map[string]any{"alias": " \u2003"}))
	for _, raw := range []json.RawMessage{nil, {}, json.RawMessage("{"), json.RawMessage("null"), json.RawMessage("[]"), json.RawMessage("1")} {
		if _, err := removeHost(ctx, nil, raw, input); err == nil {
			t.Fatalf("invalid root accepted: %s", raw)
		}
	}
	valid := map[string]any{"removedHosts": 1, "currentHostCleared": false}
	if err := output.Validate(valid); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"removedHosts", "currentHostCleared"} {
		value := map[string]any{"removedHosts": 1, "currentHostCleared": false}
		delete(value, field)
		if err := output.Validate(value); err == nil {
			t.Fatalf("missing field accepted: %s", field)
		}
	}
	for _, change := range []struct {
		field string
		value any
	}{
		{"removedHosts", 0}, {"removedHosts", 2}, {"removedHosts", nil}, {"currentHostCleared", nil}, {"currentHostCleared", "false"}, {"removedIndexEntries", 0}, {"extra", true},
	} {
		value := map[string]any{"removedHosts": 1, "currentHostCleared": false}
		value[change.field] = change.value
		if err := output.Validate(value); err == nil {
			t.Fatalf("invalid output accepted: %v", value)
		}
	}
	if _, err := store.UpdateSettings(ctx, config.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias}); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := removeHost(canceled, store, json.RawMessage(`{"alias":"first"}`), input); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	if _, err := store.ResolveHost(ctx, nil); err != nil {
		t.Fatalf("failed removal changed selection: %v", err)
	}
	breakConfig(t)
	failed := call(t, ctx, session, "host_remove", map[string]any{"alias": "first"})
	checkLocalError(t, failed)
	if !strings.Contains(failed.Content[0].(*mcp.TextContent).Text, "invalid configuration") {
		t.Fatal("storage error hidden")
	}
}
