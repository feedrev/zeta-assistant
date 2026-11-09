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

func TestLiveZetaSmoke(t *testing.T) {
	if os.Getenv("ZETA_LIVE_TEST") != "1" {
		t.Skip("set ZETA_LIVE_TEST=1 to use the dedicated local Zeta test stand")
	}

	baseURL := liveZetaBaseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	token := fmt.Sprintf("%x", id[:])
	mappingID := fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	scenarioPath := "mcp-smoke-" + token
	mappingPath := scenarioPath + "/mappings/smoke.json"
	requestPath := "/smoke-test-" + token
	expectedBody := "zeta-mcp-smoke-" + token
	stage := "start MCP"
	mutationAttempted, cleaned := false, false
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("live smoke failed at stage %q; server=%s scenario=%s mapping=%s", stage, baseURL, scenarioPath, mappingPath)
			if mutationAttempted && !cleaned {
				t.Log("Remote state was left for inspection; no automatic retry, rollback, stop or cleanup was attempted after failure.")
			}
		}
	})

	call, closeSession := startLiveMCP(t, ctx, "project_create", "host_add", "scenarios_list", "object_create",
		"scenario_file_write", "file_read", "scenario_activate", "journal_list", "journal_get",
		"scenario_stop", "journal_clear", "object_delete")
	const host = "live-smoke"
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
	inactive := func(nextStage string, scenarios []any) {
		t.Helper()
		state := remote(nextStage, "scenarios_list", nil, http.StatusOK)
		if !reflect.DeepEqual(state["scenarios"], scenarios) || state["activeScenario"] != nil ||
			len(state["installedMappings"].([]any)) != 0 {
			t.Fatalf("%s: refusing to change a non-isolated stand: %+v", stage, state)
		}
		// На новом Zeta cleanupRequired=true; это не признак наличия пользовательского сценария.
		t.Logf("%s: cleanupRequired=%v", stage, state["cleanupRequired"])
	}

	stage = "register temporary project and host"
	project := call("project_create", map[string]any{"name": "Live smoke"}, false)["project"].(map[string]any)
	call("host_add", map[string]any{"alias": host, "projectId": project["id"],
		"baseUrl": baseURL + "/__admin/zeta/api"}, false)
	inactive("preflight: empty scenario state", []any{})
	page := remote("preflight: empty journal", "journal_list", map[string]any{"limit": 1}, http.StatusOK)
	if page["total"] != float64(0) {
		t.Fatalf("%s: refusing activation that would clear existing journal entries: %+v", stage, page)
	}

	mutationAttempted = true
	created := remote("create scenario", "object_create", map[string]any{
		"area": "scenarios", "path": scenarioPath, "type": "scenario"}, http.StatusCreated)
	if created["path"] != scenarioPath || created["type"] != "scenario" {
		t.Fatalf("%s: unexpected created scenario: %+v", stage, created)
	}
	remote("create mapping file", "object_create", map[string]any{
		"area": "scenarios", "path": mappingPath, "type": "file"}, http.StatusCreated)
	mappingJSON := fmt.Sprintf(
		"{\"id\":%q,\"request\":{\"method\":\"GET\",\"url\":%q},\"response\":{\"status\":200,\"body\":%q}}",
		mappingID, requestPath, expectedBody)
	saved := remote("write mapping", "scenario_file_write", map[string]any{
		"path": mappingPath, "content": mappingJSON}, http.StatusOK)
	if saved["saved"] != true || saved["mappingUpdated"] != false {
		t.Fatalf("%s: unexpected save result: %+v", stage, saved)
	}
	content := remote("read mapping", "file_read", map[string]any{
		"area": "scenarios", "path": mappingPath}, http.StatusOK)
	if content["content"] != mappingJSON {
		t.Fatalf("%s: mapping content differs: %+v", stage, content)
	}

	inactive("pre-activation: only the test scenario", []any{scenarioPath})
	page = remote("pre-activation: empty journal", "journal_list", map[string]any{"limit": 1}, http.StatusOK)
	if page["total"] != float64(0) {
		t.Fatalf("%s: journal changed during setup; refusing activation: %+v", stage, page)
	}
	active := remote("activate scenario", "scenario_activate", map[string]any{"path": scenarioPath}, http.StatusOK)
	expectedMappings := []any{map[string]any{"id": mappingID, "sourcePath": mappingPath}}
	if active["activeScenario"] != scenarioPath || active["cleanupRequired"] != false ||
		!reflect.DeepEqual(active["installedMappings"], expectedMappings) {
		t.Fatalf("%s: unexpected active state: %+v", stage, active)
	}

	stage = "probe mock HTTP"
	t.Log(stage)
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport:     transport,
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+requestPath, nil)
	if err != nil {
		t.Fatalf("%s: %v", stage, err)
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", stage, err)
	}
	body, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil || response.StatusCode != http.StatusOK || string(body) != expectedBody {
		t.Fatalf("%s: status=%d body=%q read=%v close=%v", stage, response.StatusCode, body, readErr, closeErr)
	}

	// ServeEvent может попасть в журнал после доставки HTTP-ответа. Повторяем только чтение.
	deadline := time.Now().Add(5 * time.Second)
	var event map[string]any
	for {
		page = remote("find matched journal event", "journal_list", map[string]any{
			"scenario": scenarioPath, "limit": 2, "offset": 0}, http.StatusOK)
		entries := page["requests"].([]any)
		if len(entries) != 0 {
			if len(entries) != 1 || page["total"] != float64(1) || page["hasMore"] != false {
				t.Fatalf("%s: unexpected traffic in test scenario: %+v", stage, page)
			}
			event = entries[0].(map[string]any)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: mock request did not appear in the journal: %+v", stage, page)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %v", stage, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	if event["matched"] != true || event["scenario"] != scenarioPath || event["noScenario"] != false ||
		event["method"] != http.MethodGet || event["url"] != requestPath || event["status"] != float64(http.StatusOK) {
		t.Fatalf("%s: request was not attributed as matched: %+v", stage, event)
	}
	detail := remote("read matched journal event", "journal_get", map[string]any{"id": event["id"]}, http.StatusOK)
	mapping, ok := detail["mapping"].(map[string]any)
	if detail["matched"] != true || detail["scenario"] != scenarioPath || !ok || mapping["id"] != mappingID {
		t.Fatalf("%s: event does not identify the installed test mapping: %+v", stage, detail)
	}

	state := remote("pre-stop: verify scenario ownership", "scenarios_list", nil, http.StatusOK)
	if state["activeScenario"] != scenarioPath || state["cleanupRequired"] != false ||
		!reflect.DeepEqual(state["scenarios"], []any{scenarioPath}) ||
		!reflect.DeepEqual(state["installedMappings"], expectedMappings) {
		t.Fatalf("%s: runtime changed outside the test; refusing stop: %+v", stage, state)
	}
	stopped := remote("stop scenario", "scenario_stop", nil, http.StatusOK)
	if stopped["activeScenario"] != nil || stopped["cleanupRequired"] != false ||
		len(stopped["installedMappings"].([]any)) != 0 {
		t.Fatalf("%s: incomplete stop: %+v", stage, stopped)
	}
	remote("clear only test scenario history", "journal_clear", map[string]any{"scenario": scenarioPath}, http.StatusNoContent)
	remote("delete only test scenario", "object_delete", map[string]any{
		"area": "scenarios", "path": scenarioPath}, http.StatusNoContent)
	inactive("verify empty scenario state after cleanup", []any{})
	cleaned = true
	stage = "close MCP"
	closeSession()
}
