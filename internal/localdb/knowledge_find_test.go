package localdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func knowledgeFindFixture(t *testing.T) (*sql.DB, Project, Project) {
	t.Helper()
	db := settingsDB(t)
	first := createTestProject(t, db)
	second, err := CreateProject(context.Background(), db, "Other")
	if err != nil {
		t.Fatal(err)
	}
	return db, first, second
}

func findTestKnowledge(t *testing.T, db *sql.DB, projectID int64, options KnowledgeFindOptions) KnowledgePage {
	t.Helper()
	page, err := FindKnowledge(context.Background(), db, projectID, options)
	if err != nil {
		t.Fatal(err)
	}
	if page.Entries == nil {
		t.Fatal("entries must be an empty array rather than null")
	}
	return page
}

func TestFindKnowledgeProjectAndAreaFilters(t *testing.T) {
	db, first, second := knowledgeFindFixture(t)
	foreign := putTestKnowledge(t, db, second.ID, KnowledgePut{Title: "Note 4", Body: "Body", Sources: []string{"source"}})
	inputs := []KnowledgePut{
		{},
		{Area: new("scenarios")},
		{Area: new("responses")},
		{Area: new("scenarios"), Path: new("folder")},
		{Area: new("scenarios"), Path: new("folder/a")},
		{Area: new("scenarios"), Path: new("folder2/a")},
		{Area: new("responses"), Path: new("folder/a")},
	}
	var all []KnowledgeEntry
	for i, input := range inputs {
		input.Title = fmt.Sprintf("Note %d", i)
		input.Body = "Body"
		input.Sources = []string{"source"}
		all = append(all, putTestKnowledge(t, db, first.ID, input))
	}
	cases := []struct {
		name    string
		options KnowledgeFindOptions
		want    []KnowledgeEntry
	}{
		{"all areas", KnowledgeFindOptions{}, all},
		{"explicit null area", KnowledgeFindOptions{AreaSet: true}, all[:1]},
		{"scenario area including null path", KnowledgeFindOptions{AreaSet: true, Area: new("scenarios")}, []KnowledgeEntry{all[1], all[3], all[4], all[5]}},
		{"response area including null path", KnowledgeFindOptions{AreaSet: true, Area: new("responses")}, []KnowledgeEntry{all[2], all[6]}},
		{"omitted area", KnowledgeFindOptions{Area: new("responses")}, all},
		{"trailing slash", KnowledgeFindOptions{AreaSet: true, Area: new("scenarios"), PathPrefix: new("folder/")}, all[4:5]},
		{"partial component", KnowledgeFindOptions{AreaSet: true, Area: new("scenarios"), PathPrefix: new("folder")}, all[3:6]},
		{"prefix case", KnowledgeFindOptions{AreaSet: true, Area: new("scenarios"), PathPrefix: new("Folder/")}, nil},
		{"exact id", KnowledgeFindOptions{ID: &all[4].ID}, all[4:5]},
		{"foreign id", KnowledgeFindOptions{ID: &foreign.ID}, nil},
		{"missing id", KnowledgeFindOptions{ID: new(int64(math.MaxInt64))}, nil},
		{"id and mismatching area", KnowledgeFindOptions{ID: &all[4].ID, AreaSet: true, Area: new("responses")}, nil},
		{"id and null area", KnowledgeFindOptions{ID: &all[4].ID, AreaSet: true}, nil},
		{"all filters", KnowledgeFindOptions{ID: &all[4].ID, AreaSet: true, Area: new("scenarios"), PathPrefix: new("folder/"), Q: "Note 4", Limit: new(1)}, all[4:5]},
		{"id and mismatching text", KnowledgeFindOptions{ID: &all[4].ID, Q: "missing"}, nil},
		{"id keeps offset", KnowledgeFindOptions{ID: &all[4].ID, Offset: 1}, nil},
		{"null area and text", KnowledgeFindOptions{AreaSet: true, Q: "Note 0"}, all[:1]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := findTestKnowledge(t, db, first.ID, tc.options)
			want := tc.want
			if want == nil {
				want = []KnowledgeEntry{}
			}
			limit := 20
			if tc.options.Limit != nil {
				limit = *tc.options.Limit
			}
			if !reflect.DeepEqual(page.Entries, want) || page.HasMore || page.Limit != limit || page.Offset != tc.options.Offset {
				t.Fatalf("got %+v; want %+v", page, want)
			}
		})
	}
	other := findTestKnowledge(t, db, second.ID, KnowledgeFindOptions{})
	if !reflect.DeepEqual(other.Entries, []KnowledgeEntry{foreign}) {
		t.Fatalf("project isolation: %+v", other)
	}
	unknown := findTestKnowledge(t, db, 999, KnowledgeFindOptions{})
	if len(unknown.Entries) != 0 || unknown.HasMore {
		t.Fatalf("unknown positive project: %+v", unknown)
	}
	for _, entry := range all {
		if got := readKnowledgeFixture(t, db, first.ID, entry.ID); !reflect.DeepEqual(got, entry) {
			t.Fatalf("search changed note: %+v / %+v", got, entry)
		}
	}
}

func TestFindKnowledgeLiteralTextAndDecodedSources(t *testing.T) {
	db, project, other := knowledgeFindFixture(t)
	inputs := []KnowledgePut{
		{Title: "MiXeD Payment", Body: "Status", Sources: []string{"alpha", "beta", "alpha"}},
		{Area: new("scenarios"), Path: new("A%_\\Ж.json"), Title: "Файл", Body: "path record", Sources: []string{"first source", "Счёт"}},
		{Title: "Escapes", Body: "BodyOnly %_\\", Sources: []string{"quoted \"value\"", "line\nbreak", "tab\there", "<tag>&", "before\u2028after"}},
		{Title: "Literal escapes", Body: "Other", Sources: []string{"Ж", "literal \\u0416", "literal \\n"}},
		{Title: "é", Body: "Composed", Sources: []string{"plain"}},
		{Title: "e\u0301", Body: "three   spaces", Sources: []string{"plain"}},
		{Title: "Before\x00After", Body: "value\x00inside", Sources: []string{"source\x00inside"}},
	}
	var all []KnowledgeEntry
	for _, input := range inputs {
		all = append(all, putTestKnowledge(t, db, project.ID, input))
	}
	putTestKnowledge(t, db, other.ID, inputs[0])
	// Разное представление sources в хранилище проверяет декодирование из SQLite.
	rawSources := `["\u0416","literal \\u0416","literal \\n"]`
	if _, err := db.Exec("UPDATE knowledge SET sources=? WHERE project_id=? AND id=?", rawSources, project.ID, all[3].ID); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, q string
		indexes []int
	}{
		{"empty query", "", []int{0, 1, 2, 3, 4, 5, 6}},
		{"title", "MiXeD", []int{0}},
		{"title case", "mixed", []int{0}},
		{"untrimmed query", " MiXeD ", nil},
		{"body", "BodyOnly", []int{2}},
		{"path", "A%_", []int{1}},
		{"literal wildcards", "%_", []int{1, 2}},
		{"literal backslash", "\\", []int{1, 2, 3}},
		{"source first element", "alpha", []int{0}},
		{"source second element", "Счёт", []int{1}},
		{"source case", "счёт", []int{1}},
		{"source JSON boundary", `alpha","beta`, nil},
		{"source decoded quote", `"value"`, []int{2}},
		{"source newline", "line\nbreak", []int{2}},
		{"source tab", "tab\there", []int{2}},
		{"source HTML", "<tag>&", []int{2}},
		{"source separator", "before\u2028after", []int{2}},
		{"raw HTML escape", "\\u003c", nil},
		{"decoded Unicode", "Ж", []int{1, 3}},
		{"literal Unicode escape", "\\u0416", []int{3}},
		{"literal newline escape", "\\n", []int{3}},
		{"composed Unicode", "é", []int{4}},
		{"decomposed Unicode", "e\u0301", []int{5}},
		{"whitespace is meaningful", "   ", []int{5}},
		{"NUL is literal", "\x00inside", []int{6}},
		{"before NUL title", "BEFORE\x00", []int{6}},
		{"after NUL title", "\x00AFTER", []int{6}},
		{"after NUL body", "INSIDE", []int{6}},
		{"before NUL body", "VALUE\x00", []int{6}},
		{"NUL source", "SOURCE\x00INSIDE", []int{6}},
		{"SQL punctuation", "' OR 1=1 --", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{Q: tc.q})
			want := make([]KnowledgeEntry, 0, len(tc.indexes))
			for _, i := range tc.indexes {
				want = append(want, all[i])
			}
			if !reflect.DeepEqual(page.Entries, want) || page.HasMore {
				t.Fatalf("query %q: %+v; want %+v", tc.q, page, want)
			}
		})
	}
	combined := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{AreaSet: true, Area: new("scenarios"), PathPrefix: new("A%_\\"), Q: "Счёт"})
	if !reflect.DeepEqual(combined.Entries, all[1:2]) {
		t.Fatalf("literal combined filters: %+v", combined)
	}
	for _, entry := range all {
		if got := readKnowledgeFixture(t, db, project.ID, entry.ID); !reflect.DeepEqual(got, entry) {
			t.Fatalf("search rewrote sources: %+v", got)
		}
	}
}

func TestFindKnowledgePagination(t *testing.T) {
	db, project, other := knowledgeFindFixture(t)
	var all, selected []KnowledgeEntry
	for i := range 25 {
		if i == 12 {
			putTestKnowledge(t, db, other.ID, KnowledgePut{Title: "foreign", Body: "selected", Sources: []string{"source"}})
		}
		body := "ordinary"
		if i%3 == 0 {
			body = "selected"
		}
		entry := putTestKnowledge(t, db, project.ID, KnowledgePut{Title: fmt.Sprintf("note-%02d", 24-i), Body: body, Sources: []string{"source"}})
		all = append(all, entry)
		if body == "selected" {
			selected = append(selected, entry)
		}
	}
	cases := []struct {
		name    string
		options KnowledgeFindOptions
		want    []KnowledgeEntry
		limit   int
		more    bool
	}{
		{"default", KnowledgeFindOptions{}, all[:20], 20, true},
		{"second page", KnowledgeFindOptions{Offset: 20}, all[20:], 20, false},
		{"one", KnowledgeFindOptions{Limit: new(1)}, all[:1], 1, true},
		{"last one", KnowledgeFindOptions{Limit: new(1), Offset: 24}, all[24:], 1, false},
		{"maximum", KnowledgeFindOptions{Limit: new(100)}, all, 100, false},
		{"past end", KnowledgeFindOptions{Offset: 25}, nil, 20, false},
		{"large offset", KnowledgeFindOptions{Offset: math.MaxInt64}, nil, 20, false},
		{"filters before paging", KnowledgeFindOptions{Q: "selected", Limit: new(2), Offset: 2}, selected[2:4], 2, true},
		{"last filtered page", KnowledgeFindOptions{Q: "selected", Limit: new(2), Offset: 8}, selected[8:], 2, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := findTestKnowledge(t, db, project.ID, tc.options)
			want := tc.want
			if want == nil {
				want = []KnowledgeEntry{}
			}
			if !reflect.DeepEqual(page.Entries, want) || page.Limit != tc.limit || page.Offset != tc.options.Offset || page.HasMore != tc.more {
				t.Fatalf("page %+v; want %+v limit=%d hasMore=%v", page, want, tc.limit, tc.more)
			}
		})
	}
}

func TestFindKnowledgeValidationAndBoundaries(t *testing.T) {
	db, project, _ := knowledgeFindFixture(t)
	invalid := []KnowledgeFindOptions{
		{ID: new(int64(0))},
		{ID: new(int64(-1))},
		{AreaSet: true, Area: new("")},
		{AreaSet: true, Area: new("other")},
		{PathPrefix: new("a")},
		{Area: new("responses"), PathPrefix: new("a")},
		{AreaSet: true, PathPrefix: new("a")},
		{AreaSet: true, Area: new("responses"), PathPrefix: new("")},
		{AreaSet: true, Area: new("responses"), PathPrefix: new("a\x00b")},
		{AreaSet: true, Area: new("responses"), PathPrefix: new(string([]byte{0xff}))},
		{Q: strings.Repeat("🧪", 257)},
		{Q: string([]byte{0xff})},
		{Limit: new(0)},
		{Limit: new(-1)},
		{Limit: new(101)},
		{Offset: -1},
	}
	for i, options := range invalid {
		page, err := FindKnowledge(context.Background(), db, project.ID, options)
		if !errors.Is(err, ErrInvalidArgument) || !reflect.DeepEqual(page, KnowledgePage{}) {
			t.Fatalf("invalid case %d: %+v %v", i, page, err)
		}
	}
	for _, id := range []int64{0, -1} {
		if _, err := FindKnowledge(context.Background(), db, id, KnowledgeFindOptions{}); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid project %d: %v", id, err)
		}
	}
	for _, options := range []KnowledgeFindOptions{
		{Q: strings.Repeat("🧪", 256)},
		{AreaSet: true},
		{Limit: new(1), Offset: 0},
		{Limit: new(100), Offset: math.MaxInt64},
		{AreaSet: true, Area: new("scenarios"), PathPrefix: new(".")},
		{AreaSet: true, Area: new("scenarios"), PathPrefix: new("a/..")},
		{AreaSet: true, Area: new("scenarios"), PathPrefix: new("a//")},
	} {
		page := findTestKnowledge(t, db, project.ID, options)
		if len(page.Entries) != 0 || page.HasMore {
			t.Fatalf("empty table: %+v", page)
		}
	}
	path := strings.Repeat("directory/", 600) + "   /файл"
	title := strings.Repeat("🧪", 256)
	body := strings.Repeat("🧪", 8192)
	sources := []string{strings.Repeat("🧪", 4096), strings.Repeat("🧪", 4096)}
	note := putTestKnowledge(t, db, project.ID, KnowledgePut{Area: new("responses"), Path: &path, Title: title, Body: body, Sources: sources})
	page := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{AreaSet: true, Area: new("responses"), PathPrefix: &path, Q: title})
	if !reflect.DeepEqual(page.Entries, []KnowledgeEntry{note}) {
		t.Fatal("long Unicode fields or prefix were truncated")
	}
}

func TestFindKnowledgeExactInt64IDs(t *testing.T) {
	db, project, _ := knowledgeFindFixture(t)
	first := putTestKnowledge(t, db, project.ID, KnowledgePut{Title: "First", Body: "Body", Sources: []string{"source"}})
	second := putTestKnowledge(t, db, project.ID, KnowledgePut{Title: "Second", Body: "Body", Sources: []string{"source"}})
	const largeID = int64(9007199254740993)
	if _, err := db.Exec("UPDATE knowledge SET id=? WHERE project_id=? AND id=?", largeID, project.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE knowledge SET id=? WHERE project_id=? AND id=?", int64(math.MaxInt64), project.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	first.ID = largeID
	second.ID = math.MaxInt64
	all := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{})
	if !reflect.DeepEqual(all.Entries, []KnowledgeEntry{first, second}) {
		t.Fatalf("IDs lost precision or sort order: %+v", all)
	}
	exact := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{ID: &second.ID, Limit: new(1)})
	if !reflect.DeepEqual(exact.Entries, []KnowledgeEntry{second}) || exact.HasMore {
		t.Fatalf("exact int64 filter: %+v", exact)
	}
	offset := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{Offset: 1, Limit: new(1)})
	if !reflect.DeepEqual(offset.Entries, []KnowledgeEntry{second}) || offset.HasMore {
		t.Fatalf("numeric ID ordering: %+v", offset)
	}
}

func TestFindKnowledgeNoChangesHTTPAndStorageErrors(t *testing.T) {
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer endpoint.Close()
	db, project, other := knowledgeFindFixture(t)
	ctx := context.Background()
	firstHost, err := AddHost(ctx, db, "first", endpoint.URL+"/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherHost, err := AddHost(ctx, db, "other", endpoint.URL+"/__zeta/api", other.ID)
	if err != nil {
		t.Fatal(err)
	}
	note := putTestKnowledge(t, db, project.ID, KnowledgePut{Area: new("scenarios"), Path: new("resource"), Title: "First project", Body: "Body", Sources: []string{"host=first; historical source", "same", "same"}})
	foreign := putTestKnowledge(t, db, other.ID, KnowledgePut{Title: "Other project", Body: "Body", Sources: []string{"source"}})
	card := putTestIndex(t, db, firstHost.ID, IndexPut{Area: "scenarios", Path: "resource", Kind: "file"})
	settings := updateSettings(t, db, SettingsUpdate{UsernameSet: true, Username: new("user"), CurrentHostSet: true, CurrentHost: &otherHost.Alias})
	for _, options := range []KnowledgeFindOptions{{}, {ID: &note.ID}, {AreaSet: true, Area: new("scenarios")}, {Q: "historical"}} {
		page := findTestKnowledge(t, db, project.ID, options)
		if !reflect.DeepEqual(page.Entries, []KnowledgeEntry{note}) {
			t.Fatalf("explicit project ignored: %+v", page)
		}
	}
	checkSettings(t, db, settings)
	if got := readKnowledgeFixture(t, db, project.ID, note.ID); !reflect.DeepEqual(got, note) {
		t.Fatal("read changed note")
	}
	if got := readKnowledgeFixture(t, db, other.ID, foreign.ID); !reflect.DeepEqual(got, foreign) {
		t.Fatal("read changed other project")
	}
	if got := findTestIndex(t, db, firstHost.ID, IndexFindOptions{}); !reflect.DeepEqual(got.Entries, []IndexEntry{card}) {
		t.Fatal("read changed resource index")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := FindKnowledge(canceled, db, project.ID, KnowledgeFindOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("context cancellation lost: %v", err)
	}
	// Недопустимые элементы массива — ошибка хранилища, а не успешная пустая страница.
	if _, err := db.Exec("UPDATE knowledge SET sources='[1]' WHERE project_id=? AND id=?", project.ID, note.ID); err != nil {
		t.Fatal(err)
	}
	bad, err := FindKnowledge(ctx, db, project.ID, KnowledgeFindOptions{})
	if err == nil || !strings.Contains(err.Error(), "decode knowledge sources") || !reflect.DeepEqual(bad, KnowledgePage{}) {
		t.Fatalf("source decode failure hidden: %+v %v", bad, err)
	}
	raw, err := json.Marshal(note.Sources)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE knowledge SET sources=? WHERE project_id=? AND id=?", string(raw), project.ID, note.ID); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 {
		t.Fatalf("search contacted HTTP %d times", requests.Load())
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := FindKnowledge(ctx, db, project.ID, KnowledgeFindOptions{}); err == nil {
		t.Fatal("closed database search succeeded")
	}
	reopened, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	result := findTestKnowledge(t, reopened, project.ID, KnowledgeFindOptions{})
	if !reflect.DeepEqual(result.Entries, []KnowledgeEntry{note}) {
		t.Fatalf("reopened search: %+v", result)
	}
	checkSettings(t, reopened, settings)
}

func TestFindKnowledgeUnicodeTextSearch(t *testing.T) {
	db, project, other := knowledgeFindFixture(t)
	texts := []string{"Policy Страхование Ё %_\\'\" \nLine", "policy страхование ё %_\\'\" \nline"}
	var matching []KnowledgeEntry
	for _, field := range []string{"title", "body", "path", "sources"} {
		for i, text := range texts {
			input := KnowledgePut{Title: fmt.Sprintf("%s-%d", field, i), Body: "ordinary", Sources: []string{"left", "right"}}
			switch field {
			case "title":
				input.Title = text
			case "body":
				input.Body = text
			case "path":
				input.Area = new("scenarios")
				input.Path = new("Folder/" + text)
			case "sources":
				input.Sources = append(input.Sources, text)
			}
			entry := putTestKnowledge(t, db, project.ID, input)
			putTestKnowledge(t, db, other.ID, input)
			if field == "sources" {
				raw, err := json.Marshal(input.Sources)
				if err != nil {
					t.Fatal(err)
				}
				escaped := strings.ReplaceAll(strings.ReplaceAll(string(raw), "Ё", "\\u0401"), "ё", "\\u0451")
				if _, err := db.Exec("UPDATE knowledge SET sources=? WHERE project_id=? AND id=?", escaped, project.ID, entry.ID); err != nil {
					t.Fatal(err)
				}
			}
			matching = append(matching, entry)
		}
	}
	putTestKnowledge(t, db, project.ID, KnowledgePut{Title: "plain", Body: "ordinary", Sources: []string{"left", "right"}})
	if _, err := db.Exec("UPDATE knowledge SET updated_at=? WHERE project_id=?", oldIndexTime, project.ID); err != nil {
		t.Fatal(err)
	}
	before := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{}).Entries
	matching = before[:len(matching)]
	for _, q := range []string{"policy", "POLICY", "страхование", "СТРАХОВАНИЕ", "Ё", "ё", "%", "_", "\\", "'", "\"", " \n", "LINE"} {
		t.Run(q, func(t *testing.T) {
			got := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{Q: q})
			if !reflect.DeepEqual(got.Entries, matching) || got.HasMore {
				t.Fatalf("q=%q: %+v, want %+v", q, got, matching)
			}
		})
	}
	for _, q := range []string{"страхованиё", "%missing", "_missing", "leftright", "left\",\"right", "\\u0401"} {
		got := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{Q: q})
		if len(got.Entries) != 0 || got.HasMore {
			t.Fatalf("unexpected literal/source-boundary match for %q: %+v", q, got)
		}
	}
	for _, tc := range []struct {
		options KnowledgeFindOptions
		want    []KnowledgeEntry
		more    bool
	}{
		{KnowledgeFindOptions{Q: "POLICY", Limit: new(2), Offset: 2}, matching[2:4], true},
		{KnowledgeFindOptions{Q: "POLICY", Limit: new(2), Offset: 6}, matching[6:], false},
		{KnowledgeFindOptions{Q: "POLICY", Offset: 8}, []KnowledgeEntry{}, false},
		{KnowledgeFindOptions{Q: "POLICY", AreaSet: true, Area: new("scenarios"), PathPrefix: new("folder/")}, []KnowledgeEntry{}, false},
		{KnowledgeFindOptions{Q: "POLICY", AreaSet: true, Area: new("scenarios"), PathPrefix: new("Folder/")}, matching[4:6], false},
		{KnowledgeFindOptions{Q: "POLICY", ID: &matching[0].ID}, matching[:1], false},
	} {
		got := findTestKnowledge(t, db, project.ID, tc.options)
		if !reflect.DeepEqual(got.Entries, tc.want) || got.HasMore != tc.more {
			t.Fatalf("options %+v: %+v, want %+v, hasMore=%v", tc.options, got, tc.want, tc.more)
		}
	}
	after := findTestKnowledge(t, db, project.ID, KnowledgeFindOptions{}).Entries
	if !reflect.DeepEqual(before, after) {
		t.Fatal("text search changed records or dates")
	}
}
