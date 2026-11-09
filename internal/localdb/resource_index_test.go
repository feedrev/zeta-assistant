package localdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func indexFixture(t *testing.T) (*sql.DB, Host, Host) {
	t.Helper()
	db := settingsDB(t)
	project := createTestProject(t, db)
	first, err := AddHost(context.Background(), db, "first", "https://first.example.test/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := AddHost(context.Background(), db, "second", "https://second.example.test/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	return db, first, second
}

func putTestIndex(t *testing.T, db *sql.DB, hostID int64, input IndexPut) IndexEntry {
	t.Helper()
	entry, err := PutIndex(context.Background(), db, hostID, input)
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func findTestIndex(t *testing.T, db *sql.DB, hostID int64, options IndexFindOptions) IndexPage {
	t.Helper()
	page, err := FindIndex(context.Background(), db, hostID, options)
	if err != nil {
		t.Fatal(err)
	}
	if page.Entries == nil {
		t.Fatal("entries must be a non-null array")
	}
	return page
}

func checkIndexTime(t *testing.T, value string) {
	t.Helper()
	parsed, err := time.Parse(utcMillisFormat, value)
	if err != nil || len(value) != 24 || parsed.Format(utcMillisFormat) != value {
		t.Fatalf("invalid UTC milliseconds: %q, %v", value, err)
	}
}

const (
	oldIndexTime  = "2000-01-01T00:00:00.000Z"
	seenIndexTime = "2001-02-03T04:05:06.007Z"
)

func freezeIndexTimes(t *testing.T, db *sql.DB, hostID int64, area, path string) {
	t.Helper()
	if _, err := db.Exec("UPDATE resource_index SET updated_at=?, last_seen_at=? WHERE host_id=? AND area=? AND path=?", oldIndexTime, seenIndexTime, hostID, area, path); err != nil {
		t.Fatal(err)
	}
}

func TestResourceIndexSchema(t *testing.T) {
	db, first, _ := indexFixture(t)
	if queryInt(t, db, "PRAGMA user_version") != 1 {
		t.Fatal("schema version changed")
	}
	var key string
	if err := db.QueryRow(`SELECT group_concat(name, ',') FROM (SELECT name FROM pragma_table_info('resource_index') WHERE pk>0 ORDER BY pk)`).Scan(&key); err != nil || key != "host_id,area,path" {
		t.Fatalf("primary key %q: %v", key, err)
	}
	insert := "INSERT INTO resource_index(host_id,area,path,kind,updated_at) VALUES(?,?,?,?,?)"
	if _, err := db.Exec(insert, first.ID, "responses", "card", "file", oldIndexTime); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name                            string
		host, area, path, kind, updated any
	}{
		{"duplicate", first.ID, "responses", "card", "file", oldIndexTime},
		{"unknown host", 999, "responses", "new", "file", oldIndexTime},
		{"null host", nil, "responses", "new", "file", oldIndexTime},
		{"null area", first.ID, nil, "new", "file", oldIndexTime},
		{"null path", first.ID, "responses", nil, "file", oldIndexTime},
		{"null kind", first.ID, "responses", "new", nil, oldIndexTime},
		{"null date", first.ID, "responses", "new", "file", nil},
		{"empty path", first.ID, "responses", "", "file", oldIndexTime},
		{"bad area", first.ID, "other", "new", "file", oldIndexTime},
		{"bad kind", first.ID, "responses", "new", "other", oldIndexTime},
		{"scenario in responses", first.ID, "responses", "new", "scenario", oldIndexTime},
		{"mapping in responses", first.ID, "responses", "new", "mapping", oldIndexTime},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.Exec(insert, tc.host, tc.area, tc.path, tc.kind, tc.updated); err == nil {
				t.Fatal("constraint accepted invalid row")
			}
		})
	}
	db.SetMaxIdleConns(0)
	if _, err := db.Exec("DELETE FROM hosts WHERE id=?", first.ID); err == nil {
		t.Fatal("foreign key allowed orphan")
	}
	if _, err := db.Exec(insert, 999, "responses", "other", "file", oldIndexTime); err == nil {
		t.Fatal("new connection lost foreign keys")
	}
}

func TestResourceIndexPutSummaryAndDates(t *testing.T) {
	db, first, _ := indexFixture(t)
	input := IndexPut{Area: "scenarios", Path: "demo/mappings/get.json", Kind: "file"}
	entry := putTestIndex(t, db, first.ID, input)
	if entry.Summary != nil || entry.LastSeenAt != nil {
		t.Fatalf("new optional fields: %+v", entry)
	}
	checkIndexTime(t, entry.UpdatedAt)
	cases := []struct {
		name, kind    string
		set           bool
		summary, want *string
		changed       bool
	}{
		{"omitted", "file", false, nil, nil, false},
		{"set", "file", true, new(" old summary "), new(" old summary "), true},
		{"identical", "file", true, new(" old summary "), new(" old summary "), false},
		{"preserve", "file", false, nil, new(" old summary "), false},
		{"clear", "file", true, nil, nil, true},
		{"already null", "file", true, nil, nil, false},
		{"change kind", "mapping", false, nil, nil, true},
		{"identical kind", "mapping", false, nil, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			freezeIndexTimes(t, db, first.ID, input.Area, input.Path)
			input.Kind = tc.kind
			input.SummarySet = tc.set
			input.Summary = tc.summary
			got := putTestIndex(t, db, first.ID, input)
			if got.Kind != tc.kind || !reflect.DeepEqual(got.Summary, tc.want) {
				t.Fatalf("entry %+v; want summary %v", got, tc.want)
			}
			if (got.UpdatedAt != oldIndexTime) != tc.changed {
				t.Fatalf("changed=%v, date=%s", tc.changed, got.UpdatedAt)
			}
			checkIndexTime(t, got.UpdatedAt)
			if got.LastSeenAt == nil || *got.LastSeenAt != seenIndexTime {
				t.Fatalf("manual upsert changed lastSeenAt: %+v", got)
			}
		})
	}
	got := putTestIndex(t, db, first.ID, IndexPut{Area: "responses", Path: "null.txt", Kind: "file", SummarySet: true})
	if got.Summary != nil || got.LastSeenAt != nil {
		t.Fatalf("explicit null create: %+v", got)
	}
}

func TestResourceIndexIsolationRemovalAndReopen(t *testing.T) {
	db, first, second := indexFixture(t)
	ctx := context.Background()
	one := IndexPut{Area: "scenarios", Path: "same", Kind: "scenario", SummarySet: true, Summary: new("first")}
	putTestIndex(t, db, first.ID, one)
	one.Summary = new("second")
	other := putTestIndex(t, db, second.ID, one)
	one.Area = "responses"
	one.Kind = "file"
	response := putTestIndex(t, db, first.ID, one)
	updateSettings(t, db, SettingsUpdate{UsernameSet: true, Username: new("user"), CurrentHostSet: true, CurrentHost: &second.Alias})
	for _, want := range []bool{true, false} {
		got, err := RemoveIndex(ctx, db, first.ID, "scenarios", "same")
		if err != nil || got != want {
			t.Fatalf("remove=%v %v; want %v", got, err, want)
		}
	}
	project, err := CreateProject(ctx, db, "moved")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SetHostProject(ctx, db, second.Alias, project.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := findTestIndex(t, reopened, first.ID, IndexFindOptions{}); !reflect.DeepEqual(got.Entries, []IndexEntry{response}) {
		t.Fatalf("first host: %+v", got)
	}
	if got := findTestIndex(t, reopened, second.ID, IndexFindOptions{}); !reflect.DeepEqual(got.Entries, []IndexEntry{other}) {
		t.Fatalf("second host after project move: %+v", got)
	}
	page := findTestIndex(t, reopened, first.ID, IndexFindOptions{Area: new("scenarios")})
	if len(page.Entries) != 0 || page.HasMore {
		t.Fatalf("deleted card reappeared: %+v", page)
	}
	settings, err := GetSettings(ctx, reopened)
	if err != nil || settings.Username == nil || *settings.Username != "user" || settings.CurrentHost.ID != second.ID {
		t.Fatalf("settings changed: %+v %v", settings, err)
	}
}

func TestResourceIndexLiteralFilters(t *testing.T) {
	db, first, second := indexFixture(t)
	inputs := []IndexPut{
		{Area: "responses", Path: "A%_\\Ж.txt", Kind: "file", SummarySet: true, Summary: new("Счёт %_\\А До\x00После")},
		{Area: "responses", Path: "aXXЖ.txt", Kind: "file"},
		{Area: "responses", Path: "e\u0301", Kind: "file"},
		{Area: "responses", Path: "é", Kind: "file"},
		{Area: "responses", Path: "папка", Kind: "directory"},
		{Area: "responses", Path: "папка/   ", Kind: "file"},
		{Area: "responses", Path: "папка/line\nname", Kind: "file"},
		{Area: "responses", Path: "папка2/a", Kind: "file"},
		{Area: "scenarios", Path: "payments", Kind: "scenario"},
		{Area: "scenarios", Path: "payments/mappings/a.JSON", Kind: "file", SummarySet: true, Summary: new("Needle")},
		{Area: "scenarios", Path: "payments/mappings/a.json", Kind: "mapping", SummarySet: true, Summary: new("needle")},
	}
	var all []string
	for _, input := range inputs {
		putTestIndex(t, db, first.ID, input)
		all = append(all, input.Area+":"+input.Path)
	}
	putTestIndex(t, db, second.ID, IndexPut{Area: "responses", Path: "leak", Kind: "file", SummarySet: true, Summary: new("Needle")})
	card := all[0]
	cases := []struct {
		name    string
		options IndexFindOptions
		want    []string
	}{
		{"sort", IndexFindOptions{}, all},
		{"literal wildcards", IndexFindOptions{Q: "%_"}, []string{card}},
		{"backslash", IndexFindOptions{Q: "\\"}, []string{card}},
		{"Unicode summary", IndexFindOptions{Q: "сЧЁТ"}, []string{card}},
		{"NUL summary", IndexFindOptions{Q: "\x00ПОСЛЕ"}, []string{card}},
		{"after NUL summary", IndexFindOptions{Q: "ПОСЛЕ"}, []string{card}},
		{"summary case upper", IndexFindOptions{Q: "Needle"}, all[9:11]},
		{"summary case lower", IndexFindOptions{Q: "needle"}, all[9:11]},
		{"composed Unicode", IndexFindOptions{Q: "é"}, []string{all[3]}},
		{"decomposed Unicode", IndexFindOptions{Q: "e\u0301"}, []string{all[2]}},
		{"trailing slash", IndexFindOptions{Area: new("responses"), PathPrefix: new("папка/")}, all[5:7]},
		{"literal prefix", IndexFindOptions{Area: new("responses"), PathPrefix: new("A%_\\")}, []string{card}},
		{"partial component prefix", IndexFindOptions{Area: new("responses"), PathPrefix: new("папка")}, all[4:8]},
		{"combined", IndexFindOptions{Area: new("scenarios"), PathPrefix: new("payments/"), Kind: new("mapping"), Q: "needle"}, []string{all[10]}},
		{"prefix case", IndexFindOptions{Area: new("scenarios"), PathPrefix: new("Payments/")}, nil},
		{"SQL text", IndexFindOptions{Q: "' OR 1=1 --"}, nil},
		{"kind across areas", IndexFindOptions{Kind: new("scenario")}, []string{all[8]}},
		{"whitespace query", IndexFindOptions{Q: "   "}, []string{all[5]}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := findTestIndex(t, db, first.ID, tc.options)
			var got []string
			for _, entry := range page.Entries {
				got = append(got, entry.Area+":"+entry.Path)
			}
			if !reflect.DeepEqual(got, tc.want) || page.HasMore {
				t.Fatalf("got %q (hasMore %v); want %q", got, page.HasMore, tc.want)
			}
		})
	}
}

func TestResourceIndexPagination(t *testing.T) {
	db, first, _ := indexFixture(t)
	for i := range 25 {
		putTestIndex(t, db, first.ID, IndexPut{Area: "responses", Path: fmt.Sprintf("page-%02d", i), Kind: "file"})
	}
	cases := []struct {
		name         string
		options      IndexFindOptions
		count, limit int
		more         bool
	}{
		{"default", IndexFindOptions{}, 20, 20, true},
		{"second page", IndexFindOptions{Offset: 20}, 5, 20, false},
		{"first one", IndexFindOptions{Limit: new(1)}, 1, 1, true},
		{"last one", IndexFindOptions{Limit: new(1), Offset: 24}, 1, 1, false},
		{"maximum", IndexFindOptions{Limit: new(100)}, 25, 100, false},
		{"end", IndexFindOptions{Offset: 25}, 0, 20, false},
		{"large offset", IndexFindOptions{Offset: math.MaxInt64}, 0, 20, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := findTestIndex(t, db, first.ID, tc.options)
			if len(page.Entries) != tc.count || page.Limit != tc.limit || page.Offset != tc.options.Offset || page.HasMore != tc.more {
				t.Fatalf("page %+v", page)
			}
			if tc.count > 0 && page.Entries[0].Path != fmt.Sprintf("page-%02d", tc.options.Offset) {
				t.Fatalf("wrong offset: %+v", page.Entries[0])
			}
		})
	}
}

func TestResourceIndexPathAndStringValidation(t *testing.T) {
	db, first, _ := indexFixture(t)
	ctx := context.Background()
	paths := []string{"   ", "a/\u2003", "...", "C:reply", "folder/\\reply", "line\nname", "control\u0085name", "a%2Fb+%_#", strings.Repeat("dir/", 1200) + "file"}
	for _, path := range paths {
		got := putTestIndex(t, db, first.ID, IndexPut{Area: "responses", Path: path, Kind: "file"})
		if got.Path != path {
			t.Fatalf("path normalized: %q != %q", got.Path, path)
		}
		page := findTestIndex(t, db, first.ID, IndexFindOptions{Area: new("responses"), PathPrefix: &path})
		if len(page.Entries) != 1 || page.Entries[0].Path != path {
			t.Fatalf("literal path not found: %q", path)
		}
	}
	for _, path := range []string{"", "/a", "a/", "a//b", ".", "..", "a/./b", "a/../b", "a\x00b", string([]byte{0xff})} {
		if _, err := PutIndex(ctx, db, first.ID, IndexPut{Area: "responses", Path: path, Kind: "file"}); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("put invalid path %q: %v", path, err)
		}
		if _, err := RemoveIndex(ctx, db, first.ID, "responses", path); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("remove invalid path %q: %v", path, err)
		}
	}
	summary := strings.Repeat("🧪", 2048)
	entry := putTestIndex(t, db, first.ID, IndexPut{Area: "responses", Path: "boundary", Kind: "file", SummarySet: true, Summary: &summary})
	if entry.Summary == nil || *entry.Summary != summary {
		t.Fatal("code point limit treated as byte limit")
	}
	for _, summary := range []string{"", " \u2003\n", strings.Repeat("🧪", 2049), string([]byte{0xff})} {
		if _, err := PutIndex(ctx, db, first.ID, IndexPut{Area: "responses", Path: "invalid", Kind: "file", SummarySet: true, Summary: &summary}); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid summary: %v", err)
		}
	}
	invalidFind := []IndexFindOptions{
		{Area: new("")},
		{Area: new("other")},
		{PathPrefix: new("a")},
		{Area: new("responses"), PathPrefix: new("")},
		{Area: new("responses"), PathPrefix: new("a\x00b")},
		{Area: new("responses"), PathPrefix: new(string([]byte{0xff}))},
		{Kind: new("")},
		{Kind: new("other")},
		{Area: new("responses"), Kind: new("scenario")},
		{Area: new("responses"), Kind: new("mapping")},
		{Q: strings.Repeat("🧪", 257)},
		{Q: string([]byte{0xff})},
		{Limit: new(0)},
		{Limit: new(-1)},
		{Limit: new(101)},
		{Offset: -1},
	}
	for i, options := range invalidFind {
		if _, err := FindIndex(ctx, db, first.ID, options); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid find case %d: %v", i, err)
		}
	}
	findTestIndex(t, db, first.ID, IndexFindOptions{Q: strings.Repeat("🧪", 256)})
	// Префикс может не быть полным каноническим ключом ресурса.
	for _, prefix := range []string{".", "a/..", "/", "a//"} {
		findTestIndex(t, db, first.ID, IndexFindOptions{Area: new("responses"), PathPrefix: &prefix})
	}
	for _, input := range []IndexPut{
		{Area: "other", Path: "a", Kind: "file"},
		{Area: "responses", Path: "a", Kind: "scenario"},
		{Area: "responses", Path: "a", Kind: "mapping"},
		{Area: "scenarios", Path: "a", Kind: "FILE"},
		{Area: "scenarios", Path: "a"},
	} {
		if _, err := PutIndex(ctx, db, first.ID, input); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid put %+v: %v", input, err)
		}
	}
	for _, hostID := range []int64{0, -1} {
		if _, err := FindIndex(ctx, db, hostID, IndexFindOptions{}); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("find host %d: %v", hostID, err)
		}
		if _, err := PutIndex(ctx, db, hostID, IndexPut{Area: "responses", Path: "a", Kind: "file"}); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("put host %d: %v", hostID, err)
		}
		if _, err := RemoveIndex(ctx, db, hostID, "responses", "a"); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("remove host %d: %v", hostID, err)
		}
	}
	if _, err := PutIndex(ctx, db, 999, IndexPut{Area: "responses", Path: "a", Kind: "file"}); err == nil {
		t.Fatal("unknown host accepted")
	}
}

func TestResourceIndexStorageErrorsAndNoHTTP(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(http.StatusNoContent) }))
	defer server.Close()
	db := settingsDB(t)
	project := createTestProject(t, db)
	host, err := AddHost(context.Background(), db, "local", server.URL+"/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	input := IndexPut{Area: "responses", Path: "a", Kind: "file"}
	putTestIndex(t, db, host.ID, input)
	findTestIndex(t, db, host.ID, IndexFindOptions{})
	if removed, err := RemoveIndex(context.Background(), db, host.ID, input.Area, input.Path); err != nil || !removed {
		t.Fatalf("remove %v %v", removed, err)
	}
	if calls.Load() != 0 {
		t.Fatalf("local operations performed %d HTTP requests", calls.Load())
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := FindIndex(canceled, db, host.ID, IndexFindOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("find cancellation: %v", err)
	}
	if _, err := PutIndex(canceled, db, host.ID, input); !errors.Is(err, context.Canceled) {
		t.Fatalf("put cancellation: %v", err)
	}
	if _, err := RemoveIndex(canceled, db, host.ID, input.Area, input.Path); !errors.Is(err, context.Canceled) {
		t.Fatalf("remove cancellation: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := FindIndex(context.Background(), db, host.ID, IndexFindOptions{}); err == nil {
		t.Fatal("closed DB find succeeded")
	}
	if _, err := PutIndex(context.Background(), db, host.ID, input); err == nil {
		t.Fatal("closed DB put succeeded")
	}
	if _, err := RemoveIndex(context.Background(), db, host.ID, input.Area, input.Path); err == nil {
		t.Fatal("closed DB remove succeeded")
	}
}

func TestResourceIndexConcurrentPutPreservesSummaryAndObservation(t *testing.T) {
	db, first, _ := indexFixture(t)
	input := IndexPut{Area: "responses", Path: "card", Kind: "file", SummarySet: true, Summary: new("old")}
	putTestIndex(t, db, first.ID, input)
	freezeIndexTimes(t, db, first.ID, input.Area, input.Path)
	secondDB, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer secondDB.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := make(chan struct{})
	results := make(chan error, 2)
	inputs := []IndexPut{
		{Area: "responses", Path: "card", Kind: "directory"},
		{Area: "responses", Path: "card", Kind: "file", SummarySet: true, Summary: new("new")},
	}
	for i, connection := range []*sql.DB{db, secondDB} {
		go func() {
			<-start
			_, err := PutIndex(ctx, connection, first.ID, inputs[i])
			results <- err
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	page := findTestIndex(t, db, first.ID, IndexFindOptions{})
	if len(page.Entries) != 1 {
		t.Fatalf("duplicate key: %+v", page)
	}
	got := page.Entries[0]
	if got.Summary == nil || *got.Summary != "new" || got.LastSeenAt == nil || *got.LastSeenAt != seenIndexTime {
		t.Fatalf("lost summary/observation: %+v", got)
	}
}

func TestResourceIndexUnicodeTextSearch(t *testing.T) {
	db, host, other := indexFixture(t)
	texts := []string{"Policy Страхование Ё %_\\'\" \nLine", "policy страхование ё %_\\'\" \nline"}
	for _, field := range []string{"path", "summary"} {
		for i, text := range texts {
			input := IndexPut{Area: "responses", Path: fmt.Sprintf("%s/%d", field, i), Kind: "file"}
			if field == "path" {
				input.Path = "path/" + text
			} else {
				input.SummarySet = true
				input.Summary = &text
			}
			putTestIndex(t, db, host.ID, input)
			putTestIndex(t, db, other.ID, input)
			freezeIndexTimes(t, db, host.ID, input.Area, input.Path)
		}
	}
	putTestIndex(t, db, host.ID, IndexPut{Area: "responses", Path: "plain", Kind: "directory"})
	before := findTestIndex(t, db, host.ID, IndexFindOptions{}).Entries
	var matching []IndexEntry
	for _, entry := range before {
		if entry.Path != "plain" {
			matching = append(matching, entry)
		}
	}
	for _, q := range []string{"policy", "POLICY", "страхование", "СТРАХОВАНИЕ", "Ё", "ё", "%", "_", "\\", "'", "\"", " \n", "LINE"} {
		t.Run(q, func(t *testing.T) {
			got := findTestIndex(t, db, host.ID, IndexFindOptions{Q: q})
			if !reflect.DeepEqual(got.Entries, matching) || got.HasMore {
				t.Fatalf("q=%q: %+v, want %+v", q, got, matching)
			}
		})
	}
	for _, q := range []string{"страхованиё", "%missing", "_missing"} {
		got := findTestIndex(t, db, host.ID, IndexFindOptions{Q: q})
		if len(got.Entries) != 0 || got.HasMore {
			t.Fatalf("unexpected literal match for %q: %+v", q, got)
		}
	}
	for _, tc := range []struct {
		options IndexFindOptions
		want    []IndexEntry
		more    bool
	}{
		{IndexFindOptions{Q: "POLICY", Limit: new(1), Offset: 1}, matching[1:2], true},
		{IndexFindOptions{Q: "POLICY", Limit: new(1), Offset: 3}, matching[3:], false},
		{IndexFindOptions{Q: "POLICY", Limit: new(1), Offset: 4}, []IndexEntry{}, false},
		{IndexFindOptions{Q: "POLICY", Area: new("responses"), PathPrefix: new("Path/")}, []IndexEntry{}, false},
		{IndexFindOptions{Q: "POLICY", Area: new("responses"), PathPrefix: new("path/"), Kind: new("file")}, matching[:2], false},
		{IndexFindOptions{Q: "POLICY", Kind: new("directory")}, []IndexEntry{}, false},
	} {
		got := findTestIndex(t, db, host.ID, tc.options)
		if !reflect.DeepEqual(got.Entries, tc.want) || got.HasMore != tc.more {
			t.Fatalf("options %+v: %+v, want %+v, hasMore=%v", tc.options, got, tc.want, tc.more)
		}
	}
	after := findTestIndex(t, db, host.ID, IndexFindOptions{}).Entries
	if !reflect.DeepEqual(before, after) {
		t.Fatal("text search changed records or dates")
	}
}
