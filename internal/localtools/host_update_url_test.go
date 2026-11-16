package localtools

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func hostURLSession(t *testing.T) (context.Context, *mcp.ClientSession, *config.Store, []config.HostInfo) {
	t.Helper()
	ctx, session, store := configToolSession(t, RegisterHostUpdateURL)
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
	var hosts []config.HostInfo
	for i, name := range []string{"Общий проект", "Другой проект"} {
		project, err := store.CreateProject(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		aliases := []string{"first", "second"}
		if i == 1 {
			aliases = []string{"foreign"}
		}
		for _, alias := range aliases {
			host, err := store.AddHost(ctx, alias, endpoint.URL+"/__zeta/api", project.ID)
			if err != nil {
				t.Fatal(err)
			}
			hosts = append(hosts, host)
		}
	}
	return ctx, session, store, hosts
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

func TestHostUpdateURLMCPPreservesContext(t *testing.T) {
	ctx, session, store, hosts := hostURLSession(t)
	secondURL := hosts[1].BaseURL + "/"
	second := hostURLResult(t, call(t, ctx, session, "host_update_url", map[string]any{"alias": "second", "baseUrl": secondURL}))
	if second.Host.ID != hosts[1].ID || second.Host.BaseURL != secondURL {
		t.Fatalf("explicit host update: %+v", second)
	}
	settings, err := store.GetSettings(ctx)
	if err != nil || settings.CurrentHost != nil {
		t.Fatal("URL change selected a host")
	}
	before, err := store.UpdateSettings(ctx, config.SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias, UsernameSet: true, Username: new("user")})
	if err != nil {
		t.Fatal(err)
	}
	newURL := strings.TrimSuffix(hosts[0].BaseURL, "/__zeta/api") + "/proxy/%61/__admin/zeta/api/"
	expected := *before.CurrentHost
	expected.BaseURL = newURL
	for range 2 {
		output := hostURLResult(t, call(t, ctx, session, "host_update_url", map[string]any{"alias": "first", "baseUrl": newURL}))
		if !reflect.DeepEqual(output.Host, expected) {
			t.Fatalf("current/repeated URL update: %+v", output)
		}
	}
	checkLocalError(t, call(t, ctx, session, "host_update_url", map[string]any{"baseUrl": newURL}))
	missing := call(t, ctx, session, "host_update_url", map[string]any{"alias": "missing", "baseUrl": newURL})
	checkLocalError(t, missing)
	if !strings.Contains(missing.Content[0].(*mcp.TextContent).Text, "host not found:") {
		t.Fatal("unknown alias error lost")
	}
	expectedSettings := before
	expectedSettings.CurrentHost = new(expected)
	after, err := store.GetSettings(ctx)
	if err != nil || !reflect.DeepEqual(after, expectedSettings) {
		t.Fatalf("selection/profile changed: %+v %v", after, err)
	}
	peer, err := store.ResolveHost(ctx, new("second"))
	if err != nil || !reflect.DeepEqual(peer, second.Host) {
		t.Fatal("another registration changed")
	}
}

func TestHostUpdateURLSchemasErrorsAndExactIDs(t *testing.T) {
	ctx, session, store, hosts := hostURLSession(t)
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
		checkLocalError(t, call(t, ctx, session, "host_update_url", args))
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
		checkLocalError(t, call(t, ctx, session, "host_update_url", args))
	}
	for _, raw := range []json.RawMessage{nil, {}, json.RawMessage("{"), json.RawMessage("null"), json.RawMessage("[]"), json.RawMessage("1")} {
		if _, err := updateHostURL(ctx, nil, raw, input); err == nil {
			t.Fatalf("invalid root accepted: %s", raw)
		}
	}
	const large = int64(9007199254740993)

	if _, err := store.Update(ctx, func(c *config.Config) error {
		c.Projects = append(c.Projects, config.Project{ID: large, Name: "Large"})
		c.Hosts = append(c.Hosts, config.Host{ID: math.MaxInt64, ProjectID: large, Alias: "large", BaseURL: hosts[0].BaseURL})
		return nil
	}); err != nil {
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
	if _, err := updateHostURL(canceled, store, raw, input); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	breakConfig(t)
	checkLocalError(t, call(t, ctx, session, "host_update_url", args))
}
