package localdb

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
	"time"
)

func TestRemoveHostModesAndPreservation(t *testing.T) {
	db := settingsDB(t)
	ctx := context.Background()
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer endpoint.Close()
	project := createTestProject(t, db)
	otherProject, err := CreateProject(ctx, db, "Other")
	if err != nil {
		t.Fatal(err)
	}
	var hosts []Host
	for i, alias := range []string{"first", "second", "foreign", " qa ' "} {
		projectID := project.ID
		if i == 2 {
			projectID = otherProject.ID
		}
		host, err := AddHost(ctx, db, alias, endpoint.URL+"/__zeta/api", projectID)
		if err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, host)
	}
	settings := updateSettings(t, db, SettingsUpdate{CurrentHostSet: true, CurrentHost: &hosts[0].Alias, UsernameSet: true, Username: new("user")})
	if result, err := RemoveHost(ctx, db, "first", false); !errors.Is(err, ErrHostIsCurrent) || result != (HostRemoval{}) {
		t.Fatalf("current without index: %+v %v", result, err)
	}
	for _, input := range []IndexPut{{Area: "scenarios", Path: "resource", Kind: "file"}, {Area: "responses", Path: "resource", Kind: "file"}} {
		putTestIndex(t, db, hosts[0].ID, input)
	}
	putTestIndex(t, db, hosts[1].ID, IndexPut{Area: "responses", Path: "second", Kind: "file"})
	otherCard := putTestIndex(t, db, hosts[2].ID, IndexPut{Area: "responses", Path: "foreign", Kind: "file", SummarySet: true, Summary: new("keep")})
	notes := []KnowledgeEntry{
		putTestKnowledge(t, db, project.ID, KnowledgePut{Title: "Shared", Body: "Body", Sources: []string{"host=first; " + hosts[0].BaseURL, "same", "same"}}),
		putTestKnowledge(t, db, project.ID, KnowledgePut{Area: new("scenarios"), Path: new("resource"), Title: "Resource", Body: "Body", Sources: []string{"history"}}),
		putTestKnowledge(t, db, otherProject.ID, KnowledgePut{Title: "Other", Body: "Body", Sources: []string{"history"}}),
	}
	rawSources, err := json.MarshalIndent(notes[0].Sources, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE knowledge SET sources=? WHERE id=?", string(rawSources), notes[0].ID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		alias string
		want  error
	}{{"first", ErrHostIsCurrent}, {"second", ErrHostHasIndex}, {"missing", ErrHostNotFound}} {
		result, err := RemoveHost(ctx, db, tc.alias, false)
		if !errors.Is(err, tc.want) || result != (HostRemoval{}) {
			t.Fatalf("guard %s: %+v %v", tc.alias, result, err)
		}
	}
	// Наличие знаний само по себе не мешает обычному удалению.
	result, err := RemoveHost(ctx, db, hosts[3].Alias, false)
	if err != nil || result != (HostRemoval{RemovedHosts: 1}) {
		t.Fatalf("ordinary removal: %+v %v", result, err)
	}
	result, err = RemoveHost(ctx, db, "second", true)
	if err != nil || result != (HostRemoval{RemovedHosts: 1, RemovedIndexEntries: 1}) {
		t.Fatalf("unselected purge: %+v %v", result, err)
	}
	checkSettings(t, db, settings)
	result, err = RemoveHost(ctx, db, "first", true)
	if err != nil || result != (HostRemoval{RemovedHosts: 1, RemovedIndexEntries: 2, CurrentHostCleared: true}) {
		t.Fatalf("selected purge: %+v %v", result, err)
	}
	expectedSettings := settings
	expectedSettings.CurrentHost = nil
	checkSettings(t, db, expectedSettings)
	if _, err := RemoveHost(ctx, db, "first", true); !errors.Is(err, ErrHostNotFound) {
		t.Fatalf("repeated removal: %v", err)
	}
	remaining, err := ListHosts(ctx, db)
	if err != nil || !reflect.DeepEqual(remaining, []Host{hosts[2]}) {
		t.Fatalf("other registration changed: %+v %v", remaining, err)
	}
	if page := findTestIndex(t, db, hosts[2].ID, IndexFindOptions{}); !reflect.DeepEqual(page.Entries, []IndexEntry{otherCard}) {
		t.Fatal("other host index changed")
	}
	if queryInt(t, db, "SELECT count(*) FROM resource_index") != 1 || queryInt(t, db, "SELECT count(*) FROM projects") != 2 {
		t.Fatal("unexpected deletion scope")
	}
	for i, note := range notes {
		projectID := project.ID
		if i == 2 {
			projectID = otherProject.ID
		}
		if got := readKnowledgeFixture(t, db, projectID, note.ID); !reflect.DeepEqual(got, note) {
			t.Fatal("project knowledge changed")
		}
	}
	var storedSources string
	if err := db.QueryRow("SELECT sources FROM knowledge WHERE id=?", notes[0].ID).Scan(&storedSources); err != nil || storedSources != string(rawSources) {
		t.Fatal("historical sources rewritten")
	}
	// Проект сохраняется после удаления последнего хоста и может использоваться снова.
	restored, err := AddHost(ctx, db, "restored", hosts[0].BaseURL, project.ID)
	if err != nil || restored.ProjectID != project.ID {
		t.Fatalf("last-host project lost: %+v %v", restored, err)
	}
	if page := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{}); !reflect.DeepEqual(page.Entries, notes[:2]) {
		t.Fatal("knowledge inaccessible after re-registering")
	}
	if requests.Load() != 0 {
		t.Fatalf("host removal contacted HTTP %d times", requests.Load())
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	checkSettings(t, reopened, expectedSettings)
	if page := findTestKnowledge(t, reopened, project.ID, KnowledgeFindOptions{}); !reflect.DeepEqual(page.Entries, notes[:2]) {
		t.Fatal("project knowledge changed on reopen")
	}
}

func TestRemoveHostRollbackAndErrors(t *testing.T) {
	db, first, second := indexFixture(t)
	ctx := context.Background()
	settings := updateSettings(t, db, SettingsUpdate{CurrentHostSet: true, CurrentHost: &first.Alias, UsernameSet: true, Username: new("user")})
	cards := []IndexEntry{
		putTestIndex(t, db, first.ID, IndexPut{Area: "responses", Path: "b", Kind: "file"}),
		putTestIndex(t, db, first.ID, IndexPut{Area: "scenarios", Path: "a", Kind: "file"}),
	}
	otherCard := putTestIndex(t, db, second.ID, IndexPut{Area: "responses", Path: "keep", Kind: "file"})
	note := putTestKnowledge(t, db, first.ProjectID, KnowledgePut{Title: "Keep", Body: "Body", Sources: []string{"history"}})
	beforeHosts, err := ListHosts(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	checkUnchanged := func() {
		t.Helper()
		checkSettings(t, db, settings)
		hosts, err := ListHosts(ctx, db)
		if err != nil || !reflect.DeepEqual(hosts, beforeHosts) {
			t.Fatalf("rollback lost hosts: %+v %v", hosts, err)
		}
		if page := findTestIndex(t, db, first.ID, IndexFindOptions{}); !reflect.DeepEqual(page.Entries, cards) {
			t.Fatal("rollback lost target index")
		}
		if page := findTestIndex(t, db, second.ID, IndexFindOptions{}); !reflect.DeepEqual(page.Entries, []IndexEntry{otherCard}) {
			t.Fatal("rollback changed other index")
		}
		if got := readKnowledgeFixture(t, db, first.ProjectID, note.ID); !reflect.DeepEqual(got, note) {
			t.Fatal("rollback changed knowledge")
		}
	}
	for _, trigger := range []string{
		"CREATE TEMP TRIGGER reject_removal BEFORE UPDATE OF current_host_id ON settings BEGIN SELECT RAISE(ABORT, 'injected removal failure'); END",
		"CREATE TEMP TRIGGER reject_removal BEFORE DELETE ON resource_index BEGIN SELECT RAISE(ABORT, 'injected removal failure'); END",
		"CREATE TEMP TRIGGER reject_removal BEFORE DELETE ON hosts BEGIN SELECT RAISE(ABORT, 'injected removal failure'); END",
	} {
		if _, err := db.Exec(trigger); err != nil {
			t.Fatal(err)
		}
		result, err := RemoveHost(ctx, db, first.Alias, true)
		if err == nil || !strings.Contains(err.Error(), "injected removal failure") || result != (HostRemoval{}) {
			t.Fatalf("injected failure: %+v %v", result, err)
		}
		checkUnchanged()
		if _, err := db.Exec("DROP TRIGGER reject_removal"); err != nil {
			t.Fatal(err)
		}
	}
	// Отложенное нарушение FK проявляется на COMMIT, после всех шагов удаления.
	if _, err := db.Exec("CREATE TEMP TRIGGER fail_removal_commit BEFORE DELETE ON hosts BEGIN INSERT INTO resource_index(host_id,area,path,kind,updated_at) VALUES(-1,'responses','orphan','file','2000-01-01T00:00:00.000Z'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA defer_foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	commitResult, commitErr := RemoveHost(ctx, db, first.Alias, true)
	if commitErr == nil || !strings.Contains(commitErr.Error(), "commit host removal") || commitResult != (HostRemoval{}) {
		t.Fatalf("commit failure hidden: %+v %v", commitResult, commitErr)
	}
	checkUnchanged()
	if _, err := db.Exec("DROP TRIGGER fail_removal_commit"); err != nil {
		t.Fatal(err)
	}

	// SQLite может сама завершить неудачную транзакцию. Сохраняем исходную ошибку
	// вместе с последующей ошибкой отката и не используем соединение повторно.
	if _, err := db.Exec("CREATE TEMP TRIGGER rollback_removal BEFORE DELETE ON hosts BEGIN SELECT RAISE(ROLLBACK, 'original removal failure'); END"); err != nil {
		t.Fatal(err)
	}
	result, err := RemoveHost(ctx, db, first.Alias, true)
	if err == nil || !strings.Contains(err.Error(), "original removal failure") || !strings.Contains(err.Error(), "rollback host removal") || result != (HostRemoval{}) {
		t.Fatalf("rollback error hid cause: %+v %v", result, err)
	}
	checkUnchanged()
	if queryInt(t, db, "PRAGMA foreign_keys") != 1 {
		t.Fatal("replacement connection lost FK enforcement")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if result, err := RemoveHost(canceled, db, first.Alias, true); !errors.Is(err, context.Canceled) || result != (HostRemoval{}) {
		t.Fatalf("cancellation: %+v %v", result, err)
	}
	for _, alias := range []string{"", " \u2003"} {
		if _, err := RemoveHost(ctx, nil, alias, true); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("alias validation: %q %v", alias, err)
		}
	}
	// Временный триггер отката принадлежал отброшенному соединению.
	result, err = RemoveHost(ctx, db, first.Alias, true)
	if err != nil || result != (HostRemoval{RemovedHosts: 1, RemovedIndexEntries: 2, CurrentHostCleared: true}) {
		t.Fatalf("connection unusable after rollback error: %+v %v", result, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveHost(ctx, db, second.Alias, true); err == nil {
		t.Fatal("closed DB succeeded")
	}
}

func TestRemoveHostConcurrentAndLocked(t *testing.T) {
	firstDB, first, _ := indexFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	secondDB, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer secondDB.Close()
	// Конкурирующий процесс успевает записать новый выбор и индекс до проверок удаления.
	// Удаляющая операция должна сначала получить блокировку записи SQLite.
	holder, err := firstDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer holder.ExecContext(context.Background(), "ROLLBACK")
	if _, err := holder.ExecContext(ctx, "UPDATE settings SET current_host_id=? WHERE id=1", first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.ExecContext(ctx, "INSERT INTO resource_index(host_id,area,path,kind,updated_at) VALUES(?,?,?,?,?)", first.ID, "responses", "raced", "file", "2000-01-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := secondDB.ExecContext(ctx, "PRAGMA busy_timeout=50"); err != nil {
		t.Fatal(err)
	}
	if result, err := RemoveHost(ctx, secondDB, first.Alias, false); err == nil || !strings.Contains(err.Error(), "lock for host removal") || result != (HostRemoval{}) {
		t.Fatalf("writer lock ignored: %+v %v", result, err)
	}
	if _, err := holder.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveHost(ctx, secondDB, first.Alias, false); !errors.Is(err, ErrHostIsCurrent) {
		t.Fatalf("selection guard was stale: %v", err)
	}
	if _, err := holder.ExecContext(ctx, "UPDATE settings SET current_host_id=NULL WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveHost(ctx, secondDB, first.Alias, false); !errors.Is(err, ErrHostHasIndex) {
		t.Fatalf("index guard was stale: %v", err)
	}
	if err := holder.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := secondDB.ExecContext(ctx, "PRAGMA busy_timeout=5000"); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	type removal struct {
		result HostRemoval
		err    error
	}
	results := make(chan removal, 2)
	for _, db := range []*sql.DB{firstDB, secondDB} {
		go func(db *sql.DB) {
			<-start
			result, err := RemoveHost(ctx, db, first.Alias, true)
			results <- removal{result, err}
		}(db)
	}
	close(start)
	successes, missing := 0, 0
	for range 2 {
		result := <-results
		if result.err == nil && result.result == (HostRemoval{RemovedHosts: 1, RemovedIndexEntries: 1}) {
			successes++
		} else if errors.Is(result.err, ErrHostNotFound) && result.result == (HostRemoval{}) {
			missing++
		} else {
			t.Fatalf("concurrent removal: %+v", result)
		}
	}
	if successes != 1 || missing != 1 {
		t.Fatalf("concurrent results: successes=%d missing=%d", successes, missing)
	}
	if queryInt(t, firstDB, "SELECT count(*) FROM hosts") != 1 || queryInt(t, firstDB, "SELECT count(*) FROM projects") != 1 {
		t.Fatal("concurrent removal changed another host/project")
	}
}

func TestRemoveHostLargeIDs(t *testing.T) {
	db := settingsDB(t)
	ctx := context.Background()
	const projectID = int64(9007199254740993)
	if _, err := db.Exec("INSERT INTO projects(id,name) VALUES(?,?)", projectID, "Large"); err != nil {
		t.Fatal(err)
	}
	for i, id := range []int64{math.MaxInt64 - 1, math.MaxInt64} {
		alias := "keep"
		if i == 1 {
			alias = "remove"
		}
		if _, err := db.Exec("INSERT INTO hosts(id,project_id,alias,base_url) VALUES(?,?,?,?)", id, projectID, alias, "https://example.test/__zeta/api"); err != nil {
			t.Fatal(err)
		}
		putTestIndex(t, db, id, IndexPut{Area: "responses", Path: "entry", Kind: "file"})
	}
	note := putTestKnowledge(t, db, projectID, KnowledgePut{Title: "Keep", Body: "Body", Sources: []string{"history"}})
	updateSettings(t, db, SettingsUpdate{CurrentHostSet: true, CurrentHost: new("remove")})
	result, err := RemoveHost(ctx, db, "remove", true)
	if err != nil || result != (HostRemoval{RemovedHosts: 1, RemovedIndexEntries: 1, CurrentHostCleared: true}) {
		t.Fatalf("large ID removal: %+v %v", result, err)
	}
	hosts, err := ListHosts(ctx, db)
	if err != nil || len(hosts) != 1 || hosts[0].ID != math.MaxInt64-1 || hosts[0].ProjectID != projectID {
		t.Fatalf("large neighbor damaged: %+v %v", hosts, err)
	}
	if got := readKnowledgeFixture(t, db, projectID, note.ID); !reflect.DeepEqual(got, note) {
		t.Fatal("large project knowledge changed")
	}
}
