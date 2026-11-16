package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStdioJSONConfigAndHTTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	binary := stdioTestBinary(t, ctx)
	dataDir := t.TempDir()
	var counts [3]atomic.Int64
	endpoints := make([]*httptest.Server, 3)
	for i := range endpoints {
		endpoints[i] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			counts[i].Add(1)
			if r.Method != "GET" || r.URL.Path != "/__zeta/api/scenarios" {
				t.Errorf("unexpected HTTP: %s %s", r.Method, r.URL)
			}
			fmt.Fprint(w, `{"scenarios":[],"activeScenario":null,"installedMappings":[],"cleanupRequired":false}`)
		}))
		t.Cleanup(endpoints[i].Close)
	}
	session, closeSession := startStdioSession(t, ctx, binary, dataDir)
	if _, err := os.Lstat(filepath.Join(dataDir, "state.sqlite3")); !os.IsNotExist(err) {
		t.Fatalf("startup created SQLite: %v", err)
	}
	invoke := func(name string, args map[string]any, code string) map[string]any {
		t.Helper()
		if args == nil {
			args = map[string]any{}
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s protocol: %v", name, err)
		}
		if result.IsError != (code != "") {
			t.Fatalf("%s isError: %+v", name, result)
		}
		if len(result.Content) != 1 {
			t.Fatalf("%s content: %+v", name, result)
		}
		raw := []byte(result.Content[0].(*mcp.TextContent).Text)
		var value map[string]any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("%s JSON: %s %v", name, raw, err)
		}
		if code != "" {
			adapter, ok := value["adapterError"].(map[string]any)
			if !ok || adapter["code"] != code || value["outcome"] != "error" || value["host"] != nil || value["httpStatus"] != nil {
				t.Fatalf("%s adapter: %v", name, value)
			}
		} else if result.StructuredContent == nil {
			t.Fatalf("%s missing structured result", name)
		}
		return value
	}
	checkHTTP := func(args map[string]any, alias string, index int) {
		t.Helper()
		before := [3]int64{counts[0].Load(), counts[1].Load(), counts[2].Load()}
		value := invoke("scenarios_list", args, "")
		if value["host"] != alias || value["outcome"] != "success" || value["httpStatus"] != float64(200) {
			t.Fatalf("HTTP result: %v", value)
		}
		before[index]++
		after := [3]int64{counts[0].Load(), counts[1].Load(), counts[2].Load()}
		if before != after {
			t.Fatalf("wrong endpoint: counts=%v want=%v", after, before)
		}
	}
	invoke("scenarios_list", nil, "NO_CURRENT_HOST")
	project := invoke("project_create", map[string]any{"name": "JSON project"}, "")["project"].(map[string]any)
	for i, alias := range []string{"qa", "other"} {
		invoke("host_add", map[string]any{"alias": alias, "projectId": project["id"], "baseUrl": endpoints[i*2].URL + "/__zeta/api"}, "")
	}
	selected := invoke("settings_update", map[string]any{"username": "json-user", "currentHost": "qa"}, "")
	checkHTTP(nil, "qa", 0)
	invoke("scenarios_list", map[string]any{"host": "missing"}, "HOST_NOT_FOUND")
	invoke("host_update_url", map[string]any{"alias": "qa", "baseUrl": endpoints[1].URL + "/__zeta/api"}, "")
	selected["currentHost"].(map[string]any)["baseUrl"] = endpoints[1].URL + "/__zeta/api"
	checkHTTP(nil, "qa", 1)
	beforeRestart, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	closeSession()
	session, closeSession = startStdioSession(t, ctx, binary, dataDir)
	if got := invoke("settings_get", nil, ""); !reflect.DeepEqual(got, selected) {
		t.Fatalf("selected host lost on restart: %v want %v", got, selected)
	}
	checkHTTP(nil, "qa", 1)
	afterRestart, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err != nil || string(afterRestart) != string(beforeRestart) {
		t.Fatalf("restart or HTTP rewrote JSON: %v", err)
	}
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name != "host_remove" {
			continue
		}
		input := resolveStdioSchema(t, tool.InputSchema)
		output := resolveStdioSchema(t, tool.OutputSchema)
		for _, purge := range []any{true, false, nil} {
			args := map[string]any{"alias": "qa", "purgeLocal": purge}
			if err := input.Validate(args); err == nil {
				t.Fatal("published schema accepts purgeLocal")
			}
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "host_remove", Arguments: args})
			if err != nil || !result.IsError || result.StructuredContent != nil {
				t.Fatalf("purgeLocal reached removal: %+v %v", result, err)
			}
		}
		removed := invoke("host_remove", map[string]any{"alias": "qa"}, "")
		if !reflect.DeepEqual(removed, map[string]any{"removedHosts": float64(1), "currentHostCleared": true}) {
			t.Fatalf("removal fields: %v", removed)
		}
		if err := output.Validate(removed); err != nil {
			t.Fatal(err)
		}
		removed["removedIndexEntries"] = 0
		if err := output.Validate(removed); err == nil {
			t.Fatal("published output permits removedIndexEntries")
		}
	}
	invoke("scenarios_list", nil, "NO_CURRENT_HOST")
	invoke("scenarios_list", map[string]any{"host": "qa"}, "HOST_NOT_FOUND")
	checkHTTP(map[string]any{"host": "other"}, "other", 2)
	selected["currentHost"] = nil
	if got := invoke("settings_get", nil, ""); !reflect.DeepEqual(got, selected) {
		t.Fatalf("removal changed profile: %v", got)
	}
	closeSession()
	session, closeSession = startStdioSession(t, ctx, binary, dataDir)
	defer closeSession()
	if got := invoke("settings_get", nil, ""); !reflect.DeepEqual(got, selected) {
		t.Fatalf("cleared selection lost on restart: %v", got)
	}
	invoke("scenarios_list", nil, "NO_CURRENT_HOST")
	checkHTTP(map[string]any{"host": "other"}, "other", 2)
	closeSession()
	if _, err := os.Lstat(filepath.Join(dataDir, "state.sqlite3")); !os.IsNotExist(err) {
		t.Fatalf("MCP created SQLite: %v", err)
	}
	t.Log("MCP JSON flow passed: create/select, HTTP, URL update, restart, current removal, explicit peer, restart; no SQLite created")
}

func TestStdioIgnoresExistingSQLite(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	binary := stdioTestBinary(t, ctx)
	for _, directory := range []bool{false, true} {
		name := "file"
		if directory {
			name = "directory"
		}
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			path := filepath.Join(dataDir, "state.sqlite3")
			sentinel := path
			if directory {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				sentinel = filepath.Join(path, "keep.txt")
			}
			original := []byte("opaque legacy data; deliberately not a SQLite database\x00")
			if err := os.WriteFile(sentinel, original, 0o600); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(sentinel)
			if err != nil {
				t.Fatal(err)
			}
			session, closeSession := startStdioSession(t, ctx, binary, dataDir)
			listed, err := session.ListTools(ctx, nil)
			if err != nil || len(listed.Tools) != 26 {
				t.Fatalf("tools with existing SQLite path: %+v %v", listed, err)
			}
			for _, call := range []struct {
				name string
				args map[string]any
			}{
				{"project_create", map[string]any{"name": "JSON only"}},
				{"host_add", map[string]any{"alias": "qa", "projectId": 1, "baseUrl": "https://unused.test/__zeta/api"}},
				{"settings_update", map[string]any{"username": "user", "currentHost": "qa"}},
				{"settings_get", map[string]any{}},
			} {
				result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: call.name, Arguments: call.args})
				if err != nil || result.IsError || result.StructuredContent == nil {
					t.Fatalf("%s with legacy path: %+v %v", call.name, result, err)
				}
			}
			closeSession()
			retained, err := os.ReadFile(sentinel)
			if err != nil || string(retained) != string(original) {
				t.Fatalf("legacy bytes changed: %q %v", retained, err)
			}
			after, err := os.Stat(sentinel)
			if err != nil || !before.ModTime().Equal(after.ModTime()) {
				t.Fatalf("legacy file rewritten: %v", err)
			}
			for _, suffix := range []string{"-wal", "-shm", "-journal"} {
				if _, err := os.Lstat(path + suffix); !os.IsNotExist(err) {
					t.Fatalf("SQLite sidecar created: %s %v", suffix, err)
				}
			}
			if _, err := os.Stat(filepath.Join(dataDir, "config.json")); err != nil {
				t.Fatalf("JSON not saved: %v", err)
			}
		})
	}
}
