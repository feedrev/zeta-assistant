package localdb

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRemoveKnowledgeCycleIsolationAndReopen(t *testing.T) {
	db, project, other := knowledgeFindFixture(t)
	ctx := context.Background()
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer endpoint.Close()
	firstHost, err := AddHost(ctx, db, "first", endpoint.URL+"/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherHost, err := AddHost(ctx, db, "other", endpoint.URL+"/__zeta/api", other.ID)
	if err != nil {
		t.Fatal(err)
	}
	settings := updateSettings(t, db, SettingsUpdate{UsernameSet: true, Username: new("user"), CurrentHostSet: true, CurrentHost: &otherHost.Alias})
	input := KnowledgePut{Area: new("scenarios"), Path: new("resource"), Title: "Same title", Body: "Original body", Sources: []string{"host=first; historical source", "duplicate", "duplicate"}}
	target := putTestKnowledge(t, db, project.ID, input)
	retained := putTestKnowledge(t, db, project.ID, input)
	global := putTestKnowledge(t, db, project.ID, KnowledgePut{Title: "Project note", Body: "No area/path", Sources: []string{"source"}})
	foreign := putTestKnowledge(t, db, other.ID, input)
	card := putTestIndex(t, db, firstHost.ID, IndexPut{Area: "scenarios", Path: "resource", Kind: "file", SummarySet: true, Summary: new("hint")})
	otherCard := putTestIndex(t, db, otherHost.ID, IndexPut{Area: "responses", Path: "resource", Kind: "file"})
	before := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{ID: &target.ID})
	if !reflect.DeepEqual(before.Entries, []KnowledgeEntry{target}) {
		t.Fatalf("put/find cycle: %+v", before)
	}
	for _, attempt := range []struct{ project, id int64 }{
		{other.ID, target.ID}, {project.ID, foreign.ID}, {project.ID, 999}, {999, target.ID},
	} {
		removed, err := RemoveKnowledge(ctx, db, attempt.project, attempt.id)
		if err != nil || removed {
			t.Fatalf("missing/foreign deletion %+v: %v %v", attempt, removed, err)
		}
	}
	if got := readKnowledgeFixture(t, db, project.ID, target.ID); !reflect.DeepEqual(got, target) {
		t.Fatal("foreign deletion changed target")
	}
	for _, want := range []bool{true, false} {
		removed, err := RemoveKnowledge(ctx, db, project.ID, target.ID)
		if err != nil || removed != want {
			t.Fatalf("delete/repeat removed=%v, %v; want %v", removed, err, want)
		}
	}
	empty := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{ID: &target.ID})
	if len(empty.Entries) != 0 || empty.HasMore {
		t.Fatalf("remove/find cycle: %+v", empty)
	}
	sameProject := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{})
	if !reflect.DeepEqual(sameProject.Entries, []KnowledgeEntry{retained, global}) {
		t.Fatalf("other project notes changed: %+v", sameProject)
	}
	otherProject := findTestKnowledge(t, db, other.ID, KnowledgeFindOptions{})
	if !reflect.DeepEqual(otherProject.Entries, []KnowledgeEntry{foreign}) {
		t.Fatalf("foreign project changed: %+v", otherProject)
	}
	checkSettings(t, db, settings)
	for _, check := range []struct {
		host int64
		want IndexEntry
	}{{firstHost.ID, card}, {otherHost.ID, otherCard}} {
		if got := findTestIndex(t, db, check.host, IndexFindOptions{}); !reflect.DeepEqual(got.Entries, []IndexEntry{check.want}) {
			t.Fatalf("resource index changed: %+v", got)
		}
	}
	if queryInt(t, db, "SELECT count(*) FROM projects") != 2 || queryInt(t, db, "SELECT count(*) FROM hosts") != 2 || queryInt(t, db, "SELECT count(*) FROM knowledge") != 3 {
		t.Fatal("unexpected side effects")
	}
	if requests.Load() != 0 {
		t.Fatalf("local deletion contacted HTTP %d times", requests.Load())
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	stillMissing := findTestKnowledge(t, reopened, project.ID, KnowledgeFindOptions{ID: &target.ID})
	if len(stillMissing.Entries) != 0 {
		t.Fatal("deleted note reappeared on reopen")
	}
	if got := findTestKnowledge(t, reopened, project.ID, KnowledgeFindOptions{}); !reflect.DeepEqual(got, sameProject) {
		t.Fatalf("reopened project: %+v", got)
	}
	if got := findTestKnowledge(t, reopened, other.ID, KnowledgeFindOptions{}); !reflect.DeepEqual(got, otherProject) {
		t.Fatalf("reopened other project: %+v", got)
	}
	checkSettings(t, reopened, settings)
	if got := findTestIndex(t, reopened, firstHost.ID, IndexFindOptions{}); !reflect.DeepEqual(got.Entries, []IndexEntry{card}) {
		t.Fatal("index changed on reopen")
	}
}

func TestRemoveKnowledgeExactInt64IDs(t *testing.T) {
	db, project, other := knowledgeFindFixture(t)
	const largeProjectID = int64(9007199254740995)
	if _, err := db.Exec("UPDATE projects SET id=? WHERE id=?", largeProjectID, project.ID); err != nil {
		t.Fatal(err)
	}
	project.ID = largeProjectID
	input := KnowledgePut{Title: "Title", Body: "Body", Sources: []string{"source"}}
	first := putTestKnowledge(t, db, project.ID, input)
	last := putTestKnowledge(t, db, project.ID, input)
	foreign := putTestKnowledge(t, db, other.ID, input)
	const largeID = int64(9007199254740993)
	if _, err := db.Exec("UPDATE knowledge SET id=? WHERE project_id=? AND id=?", largeID, project.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE knowledge SET id=? WHERE project_id=? AND id=?", int64(math.MaxInt64), project.ID, last.ID); err != nil {
		t.Fatal(err)
	}
	first.ID = largeID
	last.ID = math.MaxInt64
	for _, target := range []KnowledgeEntry{first, last} {
		removed, err := RemoveKnowledge(context.Background(), db, other.ID, target.ID)
		if err != nil || removed {
			t.Fatalf("foreign large ID %d: %v %v", target.ID, removed, err)
		}
		for _, want := range []bool{true, false} {
			removed, err := RemoveKnowledge(context.Background(), db, project.ID, target.ID)
			if err != nil || removed != want {
				t.Fatalf("large ID %d: %v %v; want %v", target.ID, removed, err, want)
			}
		}
	}
	if got := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{}); len(got.Entries) != 0 {
		t.Fatalf("large ID remained: %+v", got)
	}
	if got := readKnowledgeFixture(t, db, other.ID, foreign.ID); !reflect.DeepEqual(got, foreign) {
		t.Fatal("large ID delete touched another row")
	}
}

func TestRemoveKnowledgeInvalidArgumentsAndErrors(t *testing.T) {
	db, project, other := knowledgeFindFixture(t)
	ctx := context.Background()
	entry := putTestKnowledge(t, db, project.ID, KnowledgePut{Title: "Title", Body: "Body", Sources: []string{"source"}})
	for _, args := range []struct{ project, id int64 }{
		{0, entry.ID},
		{-1, entry.ID},
		{math.MinInt64, entry.ID},
		{project.ID, 0},
		{project.ID, -1},
		{project.ID, math.MinInt64},
	} {
		removed, err := RemoveKnowledge(ctx, db, args.project, args.id)
		if removed || !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid IDs %+v: %v %v", args, removed, err)
		}
	}
	if got := readKnowledgeFixture(t, db, project.ID, entry.ID); !reflect.DeepEqual(got, entry) {
		t.Fatal("invalid arguments changed row")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if removed, err := RemoveKnowledge(canceled, db, project.ID, entry.ID); removed || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v %v", removed, err)
	}
	if got := readKnowledgeFixture(t, db, project.ID, entry.ID); !reflect.DeepEqual(got, entry) {
		t.Fatal("canceled deletion changed row")
	}
	// Ошибка после DELETE должна откатить весь SQL-оператор.
	if _, err := db.Exec(`CREATE TRIGGER reject_knowledge_delete AFTER DELETE ON knowledge BEGIN SELECT RAISE(ABORT,'test delete failure'); END`); err != nil {
		t.Fatal(err)
	}
	// Триггер также позволяет обнаружить случайное удаление в другом проекте.
	if removed, err := RemoveKnowledge(ctx, db, other.ID, entry.ID); removed || err != nil {
		t.Fatalf("foreign deletion reached stored row: %v %v", removed, err)
	}
	removed, err := RemoveKnowledge(ctx, db, project.ID, entry.ID)
	if removed || err == nil || !strings.Contains(err.Error(), "remove knowledge") || !strings.Contains(err.Error(), "test delete failure") {
		t.Fatalf("SQL failure hidden: %v %v", removed, err)
	}
	if got := readKnowledgeFixture(t, db, project.ID, entry.ID); !reflect.DeepEqual(got, entry) {
		t.Fatal("failed DELETE left partial data")
	}
	if _, err := db.Exec("DROP TRIGGER reject_knowledge_delete"); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveKnowledge(ctx, db, project.ID, entry.ID); err != nil || !removed {
		t.Fatalf("delete after failure: %v %v", removed, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveKnowledge(ctx, db, project.ID, entry.ID); removed || err == nil {
		t.Fatalf("closed DB delete: %v %v", removed, err)
	}
}
