package localdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func putTestKnowledge(t *testing.T, db *sql.DB, projectID int64, input KnowledgePut) KnowledgeEntry {
	t.Helper()
	entry, err := PutKnowledge(context.Background(), db, projectID, input)
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func readKnowledgeFixture(t *testing.T, db *sql.DB, projectID, id int64) KnowledgeEntry {
	t.Helper()
	var entry KnowledgeEntry
	var sources string
	err := db.QueryRow("SELECT id,area,path,title,body,sources,updated_at FROM knowledge WHERE project_id=? AND id=?", projectID, id).
		Scan(&entry.ID, &entry.Area, &entry.Path, &entry.Title, &entry.Body, &sources, &entry.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(sources), &entry.Sources); err != nil {
		t.Fatal(err)
	}
	return entry
}

func TestPutKnowledgeCreateReplaceAndReopen(t *testing.T) {
	db := settingsDB(t)
	project := createTestProject(t, db)
	input := KnowledgePut{
		Area: new("scenarios"), Path: new("pay/mappings/a.json"),
		Title: " Заголовок ", Body: "Строка 1\r\nСтрока 2 🧪",
		Sources: []string{"host=old; path=a%2Fb+%_#; observedAt=2026-11-04T10:00:00.007Z", " URL: https://example.test/a?x=%2F+_# ", "со слов пользователя", "со слов пользователя"},
	}
	created := putTestKnowledge(t, db, project.ID, input)
	if created.ID <= 0 || !reflect.DeepEqual(created.Area, input.Area) || !reflect.DeepEqual(created.Path, input.Path) || created.Title != input.Title || created.Body != input.Body || !reflect.DeepEqual(created.Sources, input.Sources) {
		t.Fatalf("created: %+v", created)
	}
	checkIndexTime(t, created.UpdatedAt)
	if got := readKnowledgeFixture(t, db, project.ID, created.ID); !reflect.DeepEqual(got, created) {
		t.Fatalf("stored != returned: %+v / %+v", got, created)
	}
	duplicate := putTestKnowledge(t, db, project.ID, input)
	if duplicate.ID == created.ID {
		t.Fatal("creation silently replaced another note")
	}
	input.ID = &created.ID
	input.Area = new("responses")
	input.Path = new("shared/answer.txt")
	input.Title = "Другой заголовок"
	input.Body = "Полная замена"
	input.Sources = []string{"новый источник"}
	replaced := putTestKnowledge(t, db, project.ID, input)
	if replaced.ID != created.ID || replaced.Title != input.Title || replaced.Body != input.Body || !reflect.DeepEqual(replaced.Area, input.Area) || !reflect.DeepEqual(replaced.Path, input.Path) || !reflect.DeepEqual(replaced.Sources, input.Sources) {
		t.Fatalf("full replacement: %+v", replaced)
	}
	// При замене отсутствующие area/path становятся NULL, а не сохраняются.
	input.Area = nil
	input.Path = nil
	cleared := putTestKnowledge(t, db, project.ID, input)
	if cleared.Area != nil || cleared.Path != nil || cleared.ID != created.ID {
		t.Fatalf("resource association not cleared: %+v", cleared)
	}
	projectWide := putTestKnowledge(t, db, project.ID, KnowledgePut{Title: "Проект", Body: "Без ресурса", Sources: []string{"со слов пользователя"}})
	if projectWide.Area != nil || projectWide.Path != nil {
		t.Fatalf("project note: %+v", projectWide)
	}
	areaOnly := putTestKnowledge(t, db, project.ID, KnowledgePut{Area: new("scenarios"), Title: "Область", Body: "Без пути", Sources: []string{"source"}})
	if areaOnly.Area == nil || *areaOnly.Area != "scenarios" || areaOnly.Path != nil {
		t.Fatalf("area note: %+v", areaOnly)
	}
	input.Sources[0] = "changed after save"
	if cleared.Sources[0] != "новый источник" {
		t.Fatal("returned sources alias input")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, want := range []KnowledgeEntry{cleared, duplicate, projectWide, areaOnly} {
		if got := readKnowledgeFixture(t, reopened, project.ID, want.ID); !reflect.DeepEqual(got, want) {
			t.Fatalf("reopen: %+v; want %+v", got, want)
		}
	}
}

func TestPutKnowledgeUpdatedAt(t *testing.T) {
	db := settingsDB(t)
	project := createTestProject(t, db)
	cases := []struct {
		name    string
		change  func(*KnowledgePut)
		changed bool
	}{
		{"identical", func(*KnowledgePut) {}, false},
		{"area", func(in *KnowledgePut) { in.Area = new("responses") }, true},
		{"path", func(in *KnowledgePut) { in.Path = new("other") }, true},
		{"title", func(in *KnowledgePut) { in.Title = "Other" }, true},
		{"body", func(in *KnowledgePut) { in.Body = "Other" }, true},
		{"source text", func(in *KnowledgePut) { in.Sources = []string{"other", "two"} }, true},
		{"source order", func(in *KnowledgePut) { in.Sources = []string{"two", "one"} }, true},
		{"source duplicate", func(in *KnowledgePut) { in.Sources = []string{"one", "two", "two"} }, true},
		{"clear path", func(in *KnowledgePut) { in.Path = nil }, true},
		{"clear both", func(in *KnowledgePut) { in.Area = nil; in.Path = nil }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := KnowledgePut{Area: new("scenarios"), Path: new("resource"), Title: "Title", Body: "Body", Sources: []string{"one", "two"}}
			entry := putTestKnowledge(t, db, project.ID, input)
			if _, err := db.Exec("UPDATE knowledge SET updated_at=? WHERE project_id=? AND id=?", oldIndexTime, project.ID, entry.ID); err != nil {
				t.Fatal(err)
			}
			input.ID = &entry.ID
			tc.change(&input)
			got := putTestKnowledge(t, db, project.ID, input)
			if (got.UpdatedAt != oldIndexTime) != tc.changed {
				t.Fatalf("updatedAt changed=%v: %+v", tc.changed, got)
			}
			checkIndexTime(t, got.UpdatedAt)
			identical := putTestKnowledge(t, db, project.ID, input)
			if !reflect.DeepEqual(got, identical) {
				t.Fatalf("identical replacement changed note: %+v / %+v", got, identical)
			}
		})
	}
	for _, area := range []*string{nil, new("responses")} {
		input := KnowledgePut{Area: area, Title: "Title", Body: "Body", Sources: []string{"one"}}
		entry := putTestKnowledge(t, db, project.ID, input)
		if _, err := db.Exec("UPDATE knowledge SET updated_at=? WHERE project_id=? AND id=?", oldIndexTime, project.ID, entry.ID); err != nil {
			t.Fatal(err)
		}
		input.ID = &entry.ID
		got := putTestKnowledge(t, db, project.ID, input)
		if got.UpdatedAt != oldIndexTime {
			t.Fatalf("unchanged nullable fields changed date: %+v", got)
		}
	}
}

func TestPutKnowledgeProjectsAndNoHTTP(t *testing.T) {
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer endpoint.Close()
	db := settingsDB(t)
	ctx := context.Background()
	firstProject := createTestProject(t, db)
	otherProject, err := CreateProject(ctx, db, "Other")
	if err != nil {
		t.Fatal(err)
	}
	var hosts []Host
	for i, alias := range []string{"first", "second", "other"} {
		projectID := firstProject.ID
		if i == 2 {
			projectID = otherProject.ID
		}
		host, err := AddHost(ctx, db, alias, endpoint.URL+"/__zeta/api", projectID)
		if err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, host)
	}
	settings := updateSettings(t, db, SettingsUpdate{UsernameSet: true, Username: new("user"), CurrentHostSet: true, CurrentHost: &hosts[2].Alias})
	input := KnowledgePut{Title: "Title", Body: "Body", Sources: []string{"host=first; historical source"}}
	first := putTestKnowledge(t, db, hosts[0].ProjectID, input)
	input.ID = &first.ID
	input.Body = "Updated from another host of the same project"
	shared := putTestKnowledge(t, db, hosts[1].ProjectID, input)
	if shared.ID != first.ID || shared.Body != input.Body {
		t.Fatalf("project not shared: %+v", shared)
	}
	input.Body = "Forbidden"
	for _, id := range []int64{first.ID, 999} {
		input.ID = &id
		got, err := PutKnowledge(ctx, db, hosts[2].ProjectID, input)
		if !errors.Is(err, ErrKnowledgeNotFound) || err.Error() != "knowledge not found: "+strconv.FormatInt(id, 10) || !reflect.DeepEqual(got, KnowledgeEntry{}) {
			t.Fatalf("foreign/missing id: %+v %v", got, err)
		}
	}
	input.ID = nil
	other := putTestKnowledge(t, db, otherProject.ID, input)
	if other.ID == first.ID {
		t.Fatal("IDs must be global, not project-local")
	}
	if got := readKnowledgeFixture(t, db, firstProject.ID, first.ID); !reflect.DeepEqual(got, shared) {
		t.Fatalf("foreign update changed note: %+v", got)
	}
	checkSettings(t, db, settings)
	if requests.Load() != 0 {
		t.Fatalf("knowledge contacted HTTP %d times", requests.Load())
	}
	if queryInt(t, db, "SELECT count(*) FROM resource_index") != 0 || queryInt(t, db, "SELECT count(*) FROM knowledge") != 2 {
		t.Fatal("unexpected side effects")
	}
}

func TestPutKnowledgeValidationIsAtomic(t *testing.T) {
	db := settingsDB(t)
	project := createTestProject(t, db)
	base := func() KnowledgePut {
		return KnowledgePut{Title: "Original", Body: "Original body", Sources: []string{"Original source"}}
	}
	original := putTestKnowledge(t, db, project.ID, base())
	cases := []struct {
		name   string
		change func(*KnowledgePut)
	}{
		{"empty title", func(in *KnowledgePut) { in.Title = "" }},
		{"blank title", func(in *KnowledgePut) { in.Title = " \u2003\n" }},
		{"long title", func(in *KnowledgePut) { in.Title = strings.Repeat("🧪", 257) }},
		{"invalid title Unicode", func(in *KnowledgePut) { in.Title = string([]byte{0xff}) }},
		{"empty body", func(in *KnowledgePut) { in.Body = "" }},
		{"blank body", func(in *KnowledgePut) { in.Body = " \u0085\t" }},
		{"long body", func(in *KnowledgePut) { in.Body = strings.Repeat("🧪", 8193) }},
		{"invalid body Unicode", func(in *KnowledgePut) { in.Body = string([]byte{0xff}) }},
		{"nil sources", func(in *KnowledgePut) { in.Sources = nil }},
		{"empty sources", func(in *KnowledgePut) { in.Sources = []string{} }},
		{"too many sources", func(in *KnowledgePut) { in.Sources = []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"} }},
		{"empty source", func(in *KnowledgePut) { in.Sources = []string{""} }},
		{"blank source", func(in *KnowledgePut) { in.Sources = []string{"good", " \u2003\n"} }},
		{"invalid source Unicode", func(in *KnowledgePut) { in.Sources = []string{string([]byte{0xff})} }},
		{"long source", func(in *KnowledgePut) { in.Sources = []string{strings.Repeat("🧪", 8193)} }},
		{"sources total", func(in *KnowledgePut) {
			in.Sources = []string{strings.Repeat("🧪", 4096), strings.Repeat("🧪", 4097)}
		}},
		{"empty area", func(in *KnowledgePut) { in.Area = new("") }},
		{"unknown area", func(in *KnowledgePut) { in.Area = new("Scenarios") }},
		{"path needs area", func(in *KnowledgePut) { in.Path = new("resource") }},
	}
	for _, path := range []string{"", "/a", "a/", "a//b", ".", "..", "a/./b", "a/../b", "a\x00b", string([]byte{0xff})} {
		cases = append(cases, struct {
			name   string
			change func(*KnowledgePut)
		}{"invalid path " + path, func(in *KnowledgePut) { in.Area = new("responses"); in.Path = &path }})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, id := range []*int64{nil, &original.ID} {
				input := base()
				input.ID = id
				tc.change(&input)
				entry, err := PutKnowledge(context.Background(), db, project.ID, input)
				if !errors.Is(err, ErrInvalidArgument) || !reflect.DeepEqual(entry, KnowledgeEntry{}) {
					t.Fatalf("invalid input: %+v %v", entry, err)
				}
			}
		})
	}
	for _, id := range []int64{0, -1} {
		input := base()
		input.ID = &id
		if _, err := PutKnowledge(context.Background(), db, project.ID, input); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("knowledge ID %d: %v", id, err)
		}
		if _, err := PutKnowledge(context.Background(), db, id, base()); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("project ID %d: %v", id, err)
		}
	}
	input := base()
	input.ID = new(int64(999))
	if _, err := PutKnowledge(context.Background(), db, project.ID, input); !errors.Is(err, ErrKnowledgeNotFound) {
		t.Fatalf("missing record: %v", err)
	}
	if _, err := PutKnowledge(context.Background(), db, 999, base()); err == nil {
		t.Fatal("unknown project must fail foreign key validation")
	}
	if queryInt(t, db, "SELECT count(*) FROM knowledge") != 1 {
		t.Fatal("invalid save created a row")
	}
	if got := readKnowledgeFixture(t, db, project.ID, original.ID); !reflect.DeepEqual(got, original) {
		t.Fatalf("invalid save changed record: %+v", got)
	}
}

func TestPutKnowledgeUnicodeBoundariesAndExactPaths(t *testing.T) {
	db := settingsDB(t)
	project := createTestProject(t, db)
	sources := make([]string, 8)
	for i := range sources {
		sources[i] = strings.Repeat("🧪", 1024)
	}
	input := KnowledgePut{Title: strings.Repeat("🧪", 256), Body: strings.Repeat("🧪", 8192), Sources: sources}
	entry := putTestKnowledge(t, db, project.ID, input)
	if entry.Title != input.Title || entry.Body != input.Body || !reflect.DeepEqual(entry.Sources, input.Sources) {
		t.Fatal("Unicode code point limits treated as byte limits")
	}
	for _, sources := range [][]string{
		{strings.Repeat("🧪", 8192)},
		{strings.Repeat("🧪", 4096), strings.Repeat("🧪", 4096)},
		{" first \nsource \"quoted\" ", "https://example.test/a%2Fb+%_#", "e\u0301", "é", "duplicate", "duplicate"},
		{"source\x00with NUL"},
	} {
		input.Sources = sources
		got := putTestKnowledge(t, db, project.ID, input)
		if !reflect.DeepEqual(got.Sources, sources) {
			t.Fatalf("sources rewritten: %q / %q", got.Sources, sources)
		}
	}
	for _, path := range []string{"   ", "a/\u2003", "...", "C:name", "back\\slash", "line\nname", "control\u0085name", "a%2Fb+%_#", strings.Repeat("dir/", 1200) + "file", "é", "e\u0301"} {
		input.Area = new("responses")
		input.Path = &path
		got := putTestKnowledge(t, db, project.ID, input)
		if got.Path == nil || *got.Path != path {
			t.Fatalf("path normalized: %q / %v", path, got.Path)
		}
	}
	// Обычный текст знаний не имеет ограничения на NUL.
	got := putTestKnowledge(t, db, project.ID, KnowledgePut{Title: "title\x00value", Body: "body\x00value", Sources: []string{"source"}})
	if got.Title != "title\x00value" || got.Body != "body\x00value" {
		t.Fatal("text characters rewritten")
	}
}

func TestPutKnowledgeSQLFailureAndCancellation(t *testing.T) {
	db := settingsDB(t)
	project := createTestProject(t, db)
	input := KnowledgePut{Title: "Title", Body: "Body", Sources: []string{"source"}}
	original := putTestKnowledge(t, db, project.ID, input)
	input.ID = &original.ID
	input.Title = "Changed"
	if _, err := db.Exec(`CREATE TRIGGER reject_knowledge_update AFTER UPDATE ON knowledge BEGIN SELECT RAISE(ABORT,'test update failure'); END`); err != nil {
		t.Fatal(err)
	}
	got, err := PutKnowledge(context.Background(), db, project.ID, input)
	if err == nil || !strings.Contains(err.Error(), "test update failure") || !reflect.DeepEqual(got, KnowledgeEntry{}) {
		t.Fatalf("update failure hidden: %+v %v", got, err)
	}
	if actual := readKnowledgeFixture(t, db, project.ID, original.ID); !reflect.DeepEqual(actual, original) {
		t.Fatalf("failed update left partial data: %+v", actual)
	}
	if _, err := db.Exec("DROP TRIGGER reject_knowledge_update"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_knowledge_insert AFTER INSERT ON knowledge BEGIN SELECT RAISE(ABORT,'test insert failure'); END`); err != nil {
		t.Fatal(err)
	}
	input.ID = nil
	if _, err := PutKnowledge(context.Background(), db, project.ID, input); err == nil || !strings.Contains(err.Error(), "test insert failure") {
		t.Fatalf("insert failure hidden: %v", err)
	}
	if queryInt(t, db, "SELECT count(*) FROM knowledge") != 1 {
		t.Fatal("failed insert left a row")
	}
	if _, err := db.Exec("DROP TRIGGER reject_knowledge_insert"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, id := range []*int64{nil, &original.ID} {
		input.ID = id
		if _, err := PutKnowledge(ctx, db, project.ID, input); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation lost: %v", err)
		}
	}
	if actual := readKnowledgeFixture(t, db, project.ID, original.ID); !reflect.DeepEqual(actual, original) {
		t.Fatal("canceled update changed record")
	}
	if queryInt(t, db, "SELECT count(*) FROM knowledge") != 1 {
		t.Fatal("canceled insert created a row")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []*int64{nil, &original.ID} {
		input.ID = id
		if _, err := PutKnowledge(context.Background(), db, project.ID, input); err == nil {
			t.Fatal("closed database returned success")
		}
	}
}

func TestPutKnowledgeConcurrentFullReplacement(t *testing.T) {
	db := settingsDB(t)
	project := createTestProject(t, db)
	original := putTestKnowledge(t, db, project.ID, KnowledgePut{Title: "Initial", Body: "Initial", Sources: []string{"initial"}})
	other, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	inputs := []KnowledgePut{
		{ID: &original.ID, Area: new("scenarios"), Path: new("first"), Title: "First", Body: "First body", Sources: []string{"first source"}},
		{ID: &original.ID, Area: new("responses"), Path: new("second"), Title: "Second", Body: "Second body", Sources: []string{"second source"}},
	}
	type result struct {
		entry KnowledgeEntry
		err   error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i, connection := range []*sql.DB{db, other} {
		go func() {
			<-start
			entry, err := PutKnowledge(ctx, connection, project.ID, inputs[i])
			results <- result{entry, err}
		}()
	}
	close(start)
	var saved []KnowledgeEntry
	for range 2 {
		result := <-results
		if result.err != nil {
			t.Fatal(result.err)
		}
		saved = append(saved, result.entry)
	}
	final := readKnowledgeFixture(t, db, project.ID, original.ID)
	if !reflect.DeepEqual(final, saved[0]) && !reflect.DeepEqual(final, saved[1]) {
		t.Fatalf("mixed replacement fields: %+v; saved %+v", final, saved)
	}
	if queryInt(t, db, "SELECT count(*) FROM knowledge") != 1 {
		t.Fatal("replacement inserted another row")
	}
}

func TestPutKnowledgeIdenticalSourcesJSONRepresentation(t *testing.T) {
	db := settingsDB(t)
	project := createTestProject(t, db)
	input := KnowledgePut{Title: "Title", Body: "Body", Sources: []string{"one", "<tag>", "\\folder", "é", "e\u0301", "one"}}
	original := putTestKnowledge(t, db, project.ID, input)
	// Другое представление JSON считается изменением того же массива строк.
	raw := `[ "\u006fne", "\u003ctag\u003e", "\\folder", "\u00e9", "e\u0301", "one" ]`
	if _, err := db.Exec("UPDATE knowledge SET sources=?,updated_at=? WHERE project_id=? AND id=?", raw, oldIndexTime, project.ID, original.ID); err != nil {
		t.Fatal(err)
	}
	input.ID = &original.ID
	saved := putTestKnowledge(t, db, project.ID, input)
	if saved.UpdatedAt == oldIndexTime || !reflect.DeepEqual(saved.Sources, input.Sources) {
		t.Fatalf("different source JSON must advance date and preserve values: %+v", saved)
	}
	checkIndexTime(t, saved.UpdatedAt)
	repeated := putTestKnowledge(t, db, project.ID, input)
	if !reflect.DeepEqual(repeated, saved) {
		t.Fatalf("identical serialized sources changed note: %+v / %+v", saved, repeated)
	}
}
