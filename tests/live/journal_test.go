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

func TestLiveZetaJournal(t *testing.T) {
	if os.Getenv("ZETA_LIVE_TEST") != "1" {
		t.Skip("set ZETA_LIVE_TEST=1 to use the dedicated local Zeta test stand")
	}

	baseURL := liveZetaBaseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	token := rand.Text()
	scenarioPath := "mcp-journal-" + token
	mappingPath := scenarioPath + "/mappings/journal.json"
	matchedPath := "/journal-matched-" + token
	missingPath := "/journal-missing-" + token
	responseBody := "journal-response-" + token
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	mappingID := fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	stage := "start MCP"
	mutationAttempted, cleaned := false, false
	eventIDs := map[string]string{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("live journal failed at stage %q; server=%s scenario=%s mapping=%s eventIDs=%v",
				stage, baseURL, scenarioPath, mappingPath, eventIDs)
			if mutationAttempted && !cleaned {
				t.Log("Remote state was left for inspection; no automatic retry, rollback, stop or cleanup was attempted after failure.")
			}
		}
	})

	call, closeSession := startLiveMCP(t, ctx, "project_create", "host_add", "scenarios_list",
		"scenario_files_tree", "response_files_tree", "object_create", "scenario_file_write",
		"scenario_activate", "scenario_stop", "journal_list", "journal_get", "journal_clear", "object_delete")
	const host = "live-journal"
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
	installed := []any{map[string]any{"id": mappingID, "sourcePath": mappingPath}}
	checkRuntime := func(label string, active bool) map[string]any {
		t.Helper()
		state := remote(label, "scenarios_list", nil, http.StatusOK)
		var wantActive any
		wantInstalled := []any{}
		if active {
			wantActive, wantInstalled = scenarioPath, installed
		}
		if state["activeScenario"] != wantActive || state["cleanupRequired"] != false ||
			!reflect.DeepEqual(state["installedMappings"], wantInstalled) ||
			!reflect.DeepEqual(state["scenarios"], []any{scenarioPath}) {
			t.Fatalf("%s: unexpected scenario/runtime state: %+v", stage, state)
		}
		return state
	}

	type expectedEvent struct {
		method, url, scenario string
		status                int
		matched               bool
	}
	expected := map[string]expectedEvent{}
	scenarioNames := func() []any {
		for _, event := range expected {
			if event.scenario != "" {
				return []any{scenarioPath}
			}
		}
		return []any{}
	}
	checkSummary := func(row map[string]any) expectedEvent {
		t.Helper()
		key := fmt.Sprint(row["method"]) + " " + fmt.Sprint(row["url"])
		want, exists := expected[key]
		if !exists {
			t.Fatalf("%s: unknown journal record; refusing to clear foreign traffic: %+v", stage, row)
		}
		_, hasScenario := row["scenario"]
		if row["method"] != want.method || row["url"] != want.url ||
			row["status"] != float64(want.status) || row["matched"] != want.matched ||
			row["noScenario"] != (want.scenario == "") || hasScenario != (want.scenario != "") ||
			(want.scenario != "" && row["scenario"] != want.scenario) {
			t.Fatalf("%s: journal fields differ: %+v, want %+v", stage, row, want)
		}
		eventID := row["id"].(string)
		if previous := eventIDs[key]; previous != "" && previous != eventID {
			t.Fatalf("%s: event ID changed for %s: %s -> %s", stage, key, previous, eventID)
		}
		eventIDs[key] = eventID
		return want
	}
	waitJournal := func(label string) []any {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			page := remote(label, "journal_list", map[string]any{"limit": 100, "offset": 0}, http.StatusOK)
			rows := page["requests"].([]any)
			if page["total"] != float64(len(rows)) || page["hasMore"] != false ||
				page["limit"] != float64(100) || page["offset"] != float64(0) || len(rows) > len(expected) {
				t.Fatalf("%s: unexpected full journal page: %+v", stage, page)
			}
			seen := map[string]bool{}
			for _, value := range rows {
				row := value.(map[string]any)
				checkSummary(row)
				eventID := row["id"].(string)
				if seen[eventID] {
					t.Fatalf("%s: duplicate event ID %s", stage, eventID)
				}
				seen[eventID] = true
			}
			if len(rows) == len(expected) {
				if !reflect.DeepEqual(page["scenarios"], scenarioNames()) {
					t.Fatalf("%s: historical scenario list differs: %+v", stage, page)
				}
				return rows
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: journal did not settle: %+v; want %d events", stage, page, len(expected))
			}
			select {
			case <-ctx.Done():
				t.Fatalf("%s: %v", stage, ctx.Err())
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	checkPage := func(label string, filters map[string]any, limit, offset int, wantRows []any, total int) {
		t.Helper()
		args := map[string]any{"limit": limit, "offset": offset}
		for key, value := range filters {
			args[key] = value
		}
		page := remote(label, "journal_list", args, http.StatusOK)
		if page["total"] != float64(total) || page["limit"] != float64(limit) ||
			page["offset"] != float64(offset) || page["hasMore"] != (offset+len(wantRows) < total) ||
			!reflect.DeepEqual(page["requests"], wantRows) || !reflect.DeepEqual(page["scenarios"], scenarioNames()) {
			t.Fatalf("%s: page differs: %+v; want rows=%+v total=%d", stage, page, wantRows, total)
		}
	}
	checkDetails := func(rows []any) {
		t.Helper()
		for _, value := range rows {
			summary := value.(map[string]any)
			detail := remote("get details "+summary["id"].(string), "journal_get",
				map[string]any{"id": summary["id"]}, http.StatusOK)
			want := checkSummary(detail)
			request := detail["request"].(map[string]any)
			if detail["id"] != summary["id"] || request["method"] != want.method || request["url"] != want.url {
				t.Fatalf("%s: request details differ: %+v", stage, detail)
			}
			if want.matched {
				mapping, ok := detail["mapping"].(map[string]any)
				response := detail["response"].(map[string]any)
				if !ok || mapping["id"] != mappingID || response["status"] != float64(want.status) ||
					response["body"] != responseBody {
					t.Fatalf("%s: matched mapping/response details differ: %+v", stage, detail)
				}
			} else if _, exists := detail["mapping"]; exists {
				t.Fatalf("%s: unmatched request contains a mapping: %+v", stage, detail)
			}
		}
	}

	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport:     transport,
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	generate := func(method, requestURL string, status int, matched bool, scenario string) {
		t.Helper()
		stage = "generate " + method + " " + requestURL
		t.Log(stage)
		req, err := http.NewRequestWithContext(ctx, method, baseURL+requestURL, nil)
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
			(matched && string(body) != responseBody) {
			t.Fatalf("%s: status=%d body=%q read=%v close=%v", stage, response.StatusCode, body, readErr, closeErr)
		}
		key := method + " " + requestURL
		if _, duplicate := expected[key]; duplicate {
			t.Fatalf("%s: duplicate test event key %s", stage, key)
		}
		expected[key] = expectedEvent{method: method, url: requestURL, scenario: scenario, status: status, matched: matched}
	}

	stage = "register temporary project and host"
	project := call("project_create", map[string]any{"name": "Live journal"}, false)["project"].(map[string]any)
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
	waitJournal("preflight: empty journal")

	mutationAttempted = true
	for _, object := range []struct{ path, kind string }{{scenarioPath, "scenario"}, {mappingPath, "file"}} {
		created := remote("create "+object.path, "object_create", map[string]any{
			"area": "scenarios", "path": object.path, "type": object.kind}, http.StatusCreated)
		if created["path"] != object.path || created["type"] != object.kind {
			t.Fatalf("%s: unexpected create result: %+v", stage, created)
		}
	}
	content := fmt.Sprintf(
		"{\"id\":%q,\"request\":{\"method\":\"GET\",\"urlPath\":%q},\"response\":{\"status\":200,\"body\":%q}}",
		mappingID, matchedPath, responseBody)
	saved := remote("write journal mapping", "scenario_file_write", map[string]any{
		"path": mappingPath, "content": content}, http.StatusOK)
	if saved["saved"] != true || saved["mappingUpdated"] != false {
		t.Fatalf("%s: unexpected save result: %+v", stage, saved)
	}
	state := remote("pre-activation: own scenario only", "scenarios_list", nil, http.StatusOK)
	if !reflect.DeepEqual(state["scenarios"], []any{scenarioPath}) || state["activeScenario"] != nil ||
		len(state["installedMappings"].([]any)) != 0 {
		t.Fatalf("%s: stand changed outside the test: %+v", stage, state)
	}
	waitJournal("pre-activation: empty journal")
	active := remote("activate journal scenario", "scenario_activate", map[string]any{"path": scenarioPath}, http.StatusOK)
	if active["activeScenario"] != scenarioPath || active["cleanupRequired"] != false ||
		!reflect.DeepEqual(active["installedMappings"], installed) {
		t.Fatalf("%s: unexpected active state: %+v", stage, active)
	}

	generate(http.MethodGet, matchedPath+"?n=1", http.StatusOK, true, scenarioPath)
	generate(http.MethodGet, matchedPath+"?n=2", http.StatusOK, true, scenarioPath)
	generate(http.MethodGet, missingPath+"/active", http.StatusNotFound, false, scenarioPath)
	generate(http.MethodPost, matchedPath+"?n=3", http.StatusNotFound, false, scenarioPath)
	all := waitJournal("wait for matched and unmatched events")
	unmatched := []any{}
	for _, value := range all {
		if value.(map[string]any)["matched"] == false {
			unmatched = append(unmatched, value)
		}
	}
	checkPage("list all", nil, 100, 0, all, 4)
	checkPage("filter scenario", map[string]any{"scenario": scenarioPath}, 100, 0, all, 4)
	checkPage("filter unmatched", map[string]any{"unmatched": true}, 100, 0, unmatched, 2)
	checkPage("filter scenario and unmatched", map[string]any{"scenario": scenarioPath, "unmatched": true}, 100, 0, unmatched, 2)
	// unmatched=false означает все записи, а не только matched.
	checkPage("unmatched=false includes both kinds", map[string]any{"scenario": scenarioPath, "unmatched": false}, 100, 0, all, 4)
	checkPage("noScenario excludes active scenario history", map[string]any{"noScenario": true}, 100, 0, []any{}, 0)
	// Сравниваем страницы со стабильным списком ID, не предполагая порядок timestamps.
	checkPage("first page", map[string]any{"scenario": scenarioPath}, 2, 0, all[:2], 4)
	checkPage("second page", map[string]any{"scenario": scenarioPath}, 2, 2, all[2:], 4)
	checkPage("page at end", map[string]any{"scenario": scenarioPath}, 2, 4, []any{}, 4)
	checkDetails(all)

	beforeClear := checkRuntime("before active scenario journal clear", true)
	waitJournal("verify owned records before active clear")
	remote("clear only active scenario history", "journal_clear", map[string]any{"scenario": scenarioPath}, http.StatusNoContent)
	clear(expected)
	waitJournal("active scenario history is empty")
	if after := checkRuntime("active runtime preserved by journal clear", true); !reflect.DeepEqual(after, beforeClear) {
		t.Fatalf("%s: journal clear changed runtime: %+v -> %+v", stage, beforeClear, after)
	}
	generate(http.MethodGet, matchedPath+"?n=after-clear", http.StatusOK, true, scenarioPath)
	historical := waitJournal("mapping still serves after journal clear")

	stopped := remote("stop own scenario while preserving history", "scenario_stop", nil, http.StatusOK)
	if stopped["activeScenario"] != nil || stopped["cleanupRequired"] != false ||
		len(stopped["installedMappings"].([]any)) != 0 {
		t.Fatalf("%s: incomplete stop: %+v", stage, stopped)
	}
	checkRuntime("inactive runtime after stop", false)
	if afterStop := waitJournal("historical records survive stop"); !reflect.DeepEqual(afterStop, historical) {
		t.Fatalf("%s: stop changed historical records: %+v -> %+v", stage, historical, afterStop)
	}

	// Активация очистила бы журнал: noScenario создаём после stop рядом с историей сценария.
	generate(http.MethodGet, missingPath+"/without-scenario", http.StatusNotFound, false, "")
	generate(http.MethodGet, matchedPath+"?n=inactive", http.StatusNotFound, false, "")
	mixed := waitJournal("scenario history and noScenario coexist")
	unattributed := []any{}
	for _, value := range mixed {
		if value.(map[string]any)["noScenario"] == true {
			unattributed = append(unattributed, value)
		}
	}
	checkPage("historical scenario filter while inactive", map[string]any{"scenario": scenarioPath}, 100, 0, historical, 1)
	checkPage("noScenario selects only unattributed history", map[string]any{"noScenario": true}, 100, 0, unattributed, 2)
	checkPage("noScenario unmatched filter", map[string]any{"noScenario": true, "unmatched": true}, 100, 0, unattributed, 2)
	checkDetails(unattributed)

	beforeClear = checkRuntime("before noScenario clear", false)
	waitJournal("verify owned records before noScenario clear")
	remote("clear only noScenario history", "journal_clear", map[string]any{"noScenario": true}, http.StatusNoContent)
	for key, event := range expected {
		if event.scenario == "" {
			delete(expected, key)
		}
	}
	if remaining := waitJournal("scenario history survives noScenario clear"); !reflect.DeepEqual(remaining, historical) {
		t.Fatalf("%s: noScenario clear removed scenario history: %+v", stage, remaining)
	}
	if after := checkRuntime("noScenario clear preserves runtime", false); !reflect.DeepEqual(after, beforeClear) {
		t.Fatalf("%s: noScenario clear changed runtime: %+v -> %+v", stage, beforeClear, after)
	}

	generate(http.MethodGet, missingPath+"/after-noScenario-clear", http.StatusNotFound, false, "")
	mixed = waitJournal("prepare reverse selective clear")
	remainingUnattributed := []any{}
	for _, value := range mixed {
		if value.(map[string]any)["noScenario"] == true {
			remainingUnattributed = append(remainingUnattributed, value)
		}
	}
	beforeClear = checkRuntime("before historical scenario clear", false)
	remote("clear historical scenario while inactive", "journal_clear", map[string]any{"scenario": scenarioPath}, http.StatusNoContent)
	for key, event := range expected {
		if event.scenario == scenarioPath {
			delete(expected, key)
		}
	}
	if remaining := waitJournal("noScenario history survives scenario clear"); !reflect.DeepEqual(remaining, remainingUnattributed) {
		t.Fatalf("%s: scenario clear removed noScenario history: %+v", stage, remaining)
	}
	checkPage("no historical scenarios after filtered deletion", map[string]any{"scenario": scenarioPath}, 100, 0, []any{}, 0)
	if after := checkRuntime("historical clear preserves runtime", false); !reflect.DeepEqual(after, beforeClear) {
		t.Fatalf("%s: historical clear changed runtime: %+v -> %+v", stage, beforeClear, after)
	}

	waitJournal("verify owned final noScenario record")
	remote("clear own remaining noScenario history", "journal_clear", map[string]any{"noScenario": true}, http.StatusNoContent)
	clear(expected)
	waitJournal("journal empty after selective cleanup")
	remote("delete only own scenario", "object_delete", map[string]any{
		"area": "scenarios", "path": scenarioPath}, http.StatusNoContent)
	final := remote("verify empty state after cleanup", "scenarios_list", nil, http.StatusOK)
	if len(final["scenarios"].([]any)) != 0 || final["activeScenario"] != nil ||
		len(final["installedMappings"].([]any)) != 0 || final["cleanupRequired"] != false {
		t.Fatalf("%s: unexpected final runtime: %+v", stage, final)
	}
	cleaned = true
	stage = "close MCP"
	closeSession()
}
