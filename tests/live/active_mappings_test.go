package live

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestLiveZetaActiveMappings(t *testing.T) {
	if os.Getenv("ZETA_LIVE_TEST") != "1" {
		t.Skip("set ZETA_LIVE_TEST=1 to use the dedicated local Zeta test stand")
	}

	baseURL := liveZetaBaseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	token := rand.Text()
	scenarioPath := "mcp-active-" + token
	firstPath := scenarioPath + "/mappings/first.json"
	secondPath := scenarioPath + "/mappings/second.json"
	firstURL := "/active-first-" + token
	secondURL := "/active-second-" + token
	firstBody, updatedBody, secondBody := "first-"+token, "updated-"+token, "second-"+token
	var ids [2]string
	for i := range ids {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			t.Fatal(err)
		}
		id[6] = id[6]&0x0f | 0x40
		id[8] = id[8]&0x3f | 0x80
		ids[i] = fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	}
	stage := "start MCP"
	mutationAttempted, cleaned := false, false
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("live active mappings failed at stage %q; server=%s scenario=%s first=%s second=%s UUIDs=%v",
				stage, baseURL, scenarioPath, firstPath, secondPath, ids)
			if mutationAttempted && !cleaned {
				t.Log("Remote state was left for inspection; no automatic retry, rollback, stop or cleanup was attempted after failure.")
			}
		}
	})

	call, closeSession := startLiveMCP(t, ctx, "project_create", "host_add", "scenarios_list",
		"scenario_files_tree", "response_files_tree", "object_create", "scenario_file_write",
		"file_read", "scenario_activate", "object_delete", "journal_list", "journal_clear", "scenario_stop")
	const host = "live-active"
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
	requireRuntime := func(state map[string]any, active any, installed map[string]string) {
		t.Helper()
		actual := map[string]string{}
		for _, value := range state["installedMappings"].([]any) {
			mapping := value.(map[string]any)
			id, source := mapping["id"].(string), mapping["sourcePath"].(string)
			if _, duplicate := actual[id]; duplicate {
				t.Fatalf("%s: duplicate installed UUID %s: %+v", stage, id, state)
			}
			actual[id] = source
		}
		if state["activeScenario"] != active || state["cleanupRequired"] != false ||
			!reflect.DeepEqual(actual, installed) {
			t.Fatalf("%s: runtime differs: %+v; want active=%v mappings=%v", stage, state, active, installed)
		}
	}
	checkActive := func(nextStage string, installed map[string]string) {
		t.Helper()
		state := remote(nextStage, "scenarios_list", nil, http.StatusOK)
		requireRuntime(state, scenarioPath, installed)
		if !reflect.DeepEqual(state["scenarios"], []any{scenarioPath}) {
			t.Fatalf("%s: unexpected scenarios: %+v", stage, state)
		}
	}
	writeMapping := func(nextStage, filePath, requestURL, body, id string, updated bool) {
		t.Helper()
		content := fmt.Sprintf(
			"{\"id\":%q,\"request\":{\"method\":\"GET\",\"url\":%q},\"response\":{\"status\":200,\"body\":%q}}",
			id, requestURL, body)
		saved := remote(nextStage, "scenario_file_write", map[string]any{
			"path": filePath, "content": content}, http.StatusOK)
		if saved["saved"] != true || saved["mappingUpdated"] != updated {
			t.Fatalf("%s: unexpected save result: %+v, want mappingUpdated=%v", stage, saved, updated)
		}
		file := remote(nextStage+": read persisted mapping", "file_read", map[string]any{
			"area": "scenarios", "path": filePath}, http.StatusOK)
		if file["content"] != content {
			t.Fatalf("%s: mapping file differs: %+v", stage, file)
		}
	}

	stage = "register temporary project and host"
	project := call("project_create", map[string]any{"name": "Live active mappings"}, false)["project"].(map[string]any)
	call("host_add", map[string]any{"alias": host, "projectId": project["id"],
		"baseUrl": baseURL + "/__admin/zeta/api"}, false)
	initial := remote("preflight: empty scenario state", "scenarios_list", nil, http.StatusOK)
	if len(initial["scenarios"].([]any)) != 0 || initial["activeScenario"] != nil ||
		len(initial["installedMappings"].([]any)) != 0 {
		t.Fatalf("%s: refusing to change a non-isolated stand: %+v", stage, initial)
	}
	for _, tool := range []string{"scenario_files_tree", "response_files_tree"} {
		tree := remote("preflight: empty "+tool, tool, nil, http.StatusOK)
		if len(tree["entries"].([]any)) != 0 {
			t.Fatalf("%s: refusing to change a non-empty workspace: %+v", stage, tree)
		}
	}
	page := remote("preflight: empty journal", "journal_list", map[string]any{"limit": 1}, http.StatusOK)
	if page["total"] != float64(0) {
		t.Fatalf("%s: refusing activation that would clear existing journal entries: %+v", stage, page)
	}

	mutationAttempted = true
	for _, object := range []struct{ path, kind string }{{scenarioPath, "scenario"}, {firstPath, "file"}} {
		created := remote("create "+object.path, "object_create", map[string]any{
			"area": "scenarios", "path": object.path, "type": object.kind}, http.StatusCreated)
		if created["path"] != object.path || created["type"] != object.kind {
			t.Fatalf("%s: unexpected create result: %+v", stage, created)
		}
	}
	writeMapping("write inactive first mapping", firstPath, firstURL, firstBody, ids[0], false)
	beforeActivation := remote("pre-activation: verify ownership", "scenarios_list", nil, http.StatusOK)
	if !reflect.DeepEqual(beforeActivation["scenarios"], []any{scenarioPath}) ||
		beforeActivation["activeScenario"] != nil || len(beforeActivation["installedMappings"].([]any)) != 0 {
		t.Fatalf("%s: stand changed outside the test: %+v", stage, beforeActivation)
	}
	page = remote("pre-activation: empty journal", "journal_list", map[string]any{"limit": 1}, http.StatusOK)
	if page["total"] != float64(0) {
		t.Fatalf("%s: refusing to clear new journal entries: %+v", stage, page)
	}
	firstInstalled := map[string]string{ids[0]: firstPath}
	bothInstalled := map[string]string{ids[0]: firstPath, ids[1]: secondPath}
	active := remote("activate once", "scenario_activate", map[string]any{"path": scenarioPath}, http.StatusOK)
	requireRuntime(active, scenarioPath, firstInstalled)

	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport:     transport,
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	probeCount := 0
	probe := func(nextStage, requestURL string, status int, expectedBody string) {
		t.Helper()
		stage = nextStage
		t.Log(stage)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+requestURL, nil)
		if err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 16384))
		closeErr := response.Body.Close()
		if readErr != nil || closeErr != nil || response.StatusCode != status ||
			(status == http.StatusOK && string(body) != expectedBody) {
			t.Fatalf("%s: status=%d body=%q read=%v close=%v; want status=%d body=%q",
				stage, response.StatusCode, body, readErr, closeErr, status, expectedBody)
		}
		probeCount++
	}

	probe("initial first response", firstURL, http.StatusOK, firstBody)
	writeMapping("update first mapping with same UUID", firstPath, firstURL, updatedBody, ids[0], true)
	checkActive("after first mapping update", firstInstalled)
	probe("updated first response without reactivation", firstURL, http.StatusOK, updatedBody)

	created := remote("create empty second mapping file", "object_create", map[string]any{
		"area": "scenarios", "path": secondPath, "type": "file"}, http.StatusCreated)
	if created["path"] != secondPath || created["type"] != "file" {
		t.Fatalf("%s: unexpected create result: %+v", stage, created)
	}
	// Пустой файл не устанавливается в runtime; валидный PUT добавляет новый UUID.
	checkActive("empty second file has no runtime mapping", firstInstalled)
	writeMapping("install second mapping into active scenario", secondPath, secondURL, secondBody, ids[1], true)
	checkActive("both mappings installed", bothInstalled)
	probe("second mapping works without reactivation", secondURL, http.StatusOK, secondBody)
	probe("first mapping survived adding its neighbor", firstURL, http.StatusOK, updatedBody)

	remote("delete only second mapping", "object_delete", map[string]any{
		"area": "scenarios", "path": secondPath}, http.StatusNoContent)
	checkActive("only first UUID remains installed", firstInstalled)
	probe("removed second endpoint is unmatched", secondURL, http.StatusNotFound, "")
	probe("first mapping survived deleting its neighbor", firstURL, http.StatusOK, updatedBody)

	// Проверяем matched=false, а не только HTTP 404, который мог бы вернуть обычный mapping.
	deadline := time.Now().Add(5 * time.Second)
	for {
		page = remote("verify removed mapping request in journal", "journal_list", map[string]any{
			"scenario": scenarioPath, "limit": 100, "offset": 0}, http.StatusOK)
		if page["hasMore"] != false || page["total"].(float64) > float64(probeCount) {
			t.Fatalf("%s: unexpected concurrent traffic in the test scenario: %+v", stage, page)
		}
		found := false
		for _, value := range page["requests"].([]any) {
			event := value.(map[string]any)
			if event["url"] == secondURL && event["method"] == http.MethodGet && event["matched"] == false {
				if event["scenario"] != scenarioPath || event["noScenario"] != false ||
					event["status"] != float64(http.StatusNotFound) {
					t.Fatalf("%s: unexpected unmatched attribution: %+v", stage, event)
				}
				found = true
				break
			}
		}
		// Перед очисткой ждём журналирования всех HTTP-проб, включая последнюю успешную.
		if found && page["total"] == float64(probeCount) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: journal did not record all probes and the unmatched deleted endpoint: %+v", stage, page)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %v", stage, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}

	checkActive("pre-stop: first mapping and active scenario preserved", firstInstalled)
	stopped := remote("stop own scenario", "scenario_stop", nil, http.StatusOK)
	requireRuntime(stopped, nil, map[string]string{})
	remote("clear only own scenario history", "journal_clear", map[string]any{"scenario": scenarioPath}, http.StatusNoContent)
	remote("delete only own scenario", "object_delete", map[string]any{
		"area": "scenarios", "path": scenarioPath}, http.StatusNoContent)
	final := remote("verify empty state after cleanup", "scenarios_list", nil, http.StatusOK)
	requireRuntime(final, nil, map[string]string{})
	if len(final["scenarios"].([]any)) != 0 {
		t.Fatalf("%s: scenario remains after cleanup: %+v", stage, final)
	}
	cleaned = true
	stage = "close MCP"
	closeSession()
}
