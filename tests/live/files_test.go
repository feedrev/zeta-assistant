package live

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"os"
	"path"
	"reflect"
	"testing"
	"time"
)

func TestLiveZetaFiles(t *testing.T) {
	if os.Getenv("ZETA_LIVE_TEST") != "1" {
		t.Skip("set ZETA_LIVE_TEST=1 to use the dedicated local Zeta test stand")
	}

	baseURL := liveZetaBaseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	rootPath := "mcp-files-" + rand.Text()
	stage := "start MCP"
	mutationAttempted, cleaned := false, false
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("live files failed at stage %q; server=%s root=%s in scenarios and responses", stage, baseURL, rootPath)
			if mutationAttempted && !cleaned {
				t.Log("Remote files were left for inspection; no automatic retry, rollback or cleanup was attempted after failure.")
			}
		}
	})

	call, closeSession := startLiveMCP(t, ctx, "project_create", "host_add", "scenarios_list",
		"scenario_files_tree", "response_files_tree", "object_create", "file_read",
		"scenario_file_write", "response_file_write", "object_rename", "object_delete")
	const host = "live-files"
	remote := func(nextStage, name string, args map[string]any, status int) map[string]any {
		t.Helper()
		stage = nextStage
		t.Logf("%s: %s", stage, name)
		if args == nil {
			args = map[string]any{}
		}
		args["host"] = host
		envelope := call(name, args, false)
		if envelope["host"] != host || envelope["httpStatus"] != float64(status) ||
			envelope["outcome"] != "success" || envelope["adapterError"] != nil {
			t.Fatalf("%s: unexpected envelope: %+v", stage, envelope)
		}
		if status == http.StatusNoContent {
			if envelope["data"] != nil {
				t.Fatalf("%s: expected data=null: %+v", stage, envelope)
			}
			return nil
		}
		return envelope["data"].(map[string]any)
	}

	stage = "register temporary project and host"
	project := call("project_create", map[string]any{"name": "Live files"}, false)["project"].(map[string]any)
	call("host_add", map[string]any{"alias": host, "projectId": project["id"],
		"baseUrl": baseURL + "/__admin/zeta/api"}, false)
	initialState := remote("preflight: inactive runtime", "scenarios_list", nil, http.StatusOK)
	if len(initialState["scenarios"].([]any)) != 0 || initialState["activeScenario"] != nil ||
		len(initialState["installedMappings"].([]any)) != 0 {
		t.Fatalf("%s: refusing to change a non-isolated stand: %+v", stage, initialState)
	}

	areas := []struct {
		name, treeTool, writeTool, directoryName, fileName, content string
		rootExists, directoryExists, fileExists                     bool
	}{
		{name: "scenarios", treeTool: "scenario_files_tree", writeTool: "scenario_file_write",
			directoryName: "исходная папка", fileName: "данные.txt"},
		{name: "responses", treeTool: "response_files_tree", writeTool: "response_file_write",
			directoryName: "исходная папка", fileName: "данные.txt"},
	}
	directory := func(name string, children []any) map[string]any {
		return map[string]any{"name": name, "type": "directory", "children": children, "isScenario": false}
	}
	checkState := func(label string) {
		t.Helper()
		for _, area := range areas {
			entries := []any{}
			if area.rootExists {
				rootChildren := []any{}
				if area.directoryExists {
					children := []any{}
					if area.fileExists {
						children = append(children, map[string]any{"name": area.fileName, "type": "file"})
					}
					rootChildren = append(rootChildren, directory(area.directoryName, children))
				}
				entries = append(entries, directory(rootPath, rootChildren))
			}
			tree := remote(label+": tree "+area.name, area.treeTool, nil, http.StatusOK)
			if !reflect.DeepEqual(tree["entries"], entries) {
				t.Fatalf("%s: tree differs: %+v, want %+v", stage, tree["entries"], entries)
			}
			if area.fileExists {
				filePath := path.Join(rootPath, area.directoryName, area.fileName)
				file := remote(label+": read "+area.name, "file_read", map[string]any{
					"area": area.name, "path": filePath}, http.StatusOK)
				if file["content"] != area.content {
					t.Fatalf("%s: content differs at %s: got %q, want %q", stage, filePath, file["content"], area.content)
				}
			}
		}
		state := remote(label+": unchanged runtime", "scenarios_list", nil, http.StatusOK)
		if !reflect.DeepEqual(state, initialState) {
			t.Fatalf("%s: file operations changed scenario/runtime state: %+v, want %+v", stage, state, initialState)
		}
	}
	checkState("preflight: both file areas empty")

	for i := range areas {
		area := &areas[i]
		mutationAttempted = true
		created := remote("create root "+area.name, "object_create", map[string]any{
			"area": area.name, "path": rootPath, "type": "directory"}, http.StatusCreated)
		if created["path"] != rootPath || created["type"] != "directory" {
			t.Fatalf("%s: unexpected create result: %+v", stage, created)
		}
		area.rootExists = true
		checkState("after root creation " + area.name)
	}
	for i := range areas {
		area := &areas[i]
		directoryPath := path.Join(rootPath, area.directoryName)
		created := remote("create directory "+area.name, "object_create", map[string]any{
			"area": area.name, "path": directoryPath, "type": "directory"}, http.StatusCreated)
		if created["path"] != directoryPath || created["type"] != "directory" {
			t.Fatalf("%s: unexpected create result: %+v", stage, created)
		}
		area.directoryExists = true
		checkState("after directory creation " + area.name)
	}
	for i := range areas {
		area := &areas[i]
		filePath := path.Join(rootPath, area.directoryName, area.fileName)
		created := remote("create file "+area.name, "object_create", map[string]any{
			"area": area.name, "path": filePath, "type": "file"}, http.StatusCreated)
		if created["path"] != filePath || created["type"] != "file" {
			t.Fatalf("%s: unexpected create result: %+v", stage, created)
		}
		area.fileExists = true
		checkState("after file creation " + area.name)
	}
	// Одинаковые пути с разным текстом выявляют запись или чтение в чужой области.
	for version := 1; version <= 2; version++ {
		for i := range areas {
			area := &areas[i]
			content := fmt.Sprintf("%s версия %d: Привет\nвторая строка\r\n", area.name, version)
			saved := remote(fmt.Sprintf("write %s version %d", area.name, version), area.writeTool, map[string]any{
				"path": path.Join(rootPath, area.directoryName, area.fileName), "content": content}, http.StatusOK)
			if saved["saved"] != true || saved["mappingUpdated"] != false {
				t.Fatalf("%s: unexpected save result: %+v", stage, saved)
			}
			area.content = content
			checkState(fmt.Sprintf("after write %s version %d", area.name, version))
		}
	}
	for i := range areas {
		area := &areas[i]
		newName := "переименованный файл.txt"
		renamed := remote("rename file "+area.name, "object_rename", map[string]any{
			"area": area.name, "path": path.Join(rootPath, area.directoryName, area.fileName),
			"newName": newName}, http.StatusOK)
		if renamed["path"] != path.Join(rootPath, area.directoryName, newName) {
			t.Fatalf("%s: unexpected rename result: %+v", stage, renamed)
		}
		area.fileName = newName
		checkState("after file rename " + area.name)
	}
	for i := range areas {
		area := &areas[i]
		newName := "renamed directory"
		renamed := remote("rename directory "+area.name, "object_rename", map[string]any{
			"area": area.name, "path": path.Join(rootPath, area.directoryName),
			"newName": newName}, http.StatusOK)
		if renamed["path"] != path.Join(rootPath, newName) {
			t.Fatalf("%s: unexpected rename result: %+v", stage, renamed)
		}
		area.directoryName = newName
		checkState("after directory rename " + area.name)
	}
	for i := range areas {
		area := &areas[i]
		remote("delete file "+area.name, "object_delete", map[string]any{
			"area": area.name, "path": path.Join(rootPath, area.directoryName, area.fileName)}, http.StatusNoContent)
		area.fileExists = false
		checkState("after file deletion " + area.name)
	}
	for i := range areas {
		area := &areas[i]
		remote("delete directory "+area.name, "object_delete", map[string]any{
			"area": area.name, "path": path.Join(rootPath, area.directoryName)}, http.StatusNoContent)
		area.directoryExists = false
		checkState("after directory deletion " + area.name)
	}
	for i := range areas {
		area := &areas[i]
		remote("cleanup root "+area.name, "object_delete", map[string]any{
			"area": area.name, "path": rootPath}, http.StatusNoContent)
		area.rootExists = false
		checkState("after root cleanup " + area.name)
	}
	cleaned = true
	stage = "close MCP"
	closeSession()
}
