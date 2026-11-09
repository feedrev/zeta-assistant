package localdb

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestUpdateHostURLPreservesLocalData(t *testing.T) {
	db := settingsDB(t)
	ctx := context.Background()
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer endpoint.Close()
	firstProject := createTestProject(t, db)
	otherProject, err := CreateProject(ctx, db, "Other")
	if err != nil {
		t.Fatal(err)
	}
	oldURL := endpoint.URL + "/__zeta/api"
	first, err := AddHost(ctx, db, " qa ' ", oldURL, firstProject.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := AddHost(ctx, db, "other", oldURL, otherProject.ID)
	if err != nil {
		t.Fatal(err)
	}
	settings := updateSettings(t, db, SettingsUpdate{CurrentHostSet: true, CurrentHost: &first.Alias, UsernameSet: true, Username: new("user")})
	oldSnapshot, err := ResolveHost(ctx, db, &first.Alias)
	if err != nil {
		t.Fatal(err)
	}
	cards := []IndexEntry{
		putTestIndex(t, db, first.ID, IndexPut{Area: "scenarios", Path: "resource", Kind: "file", SummarySet: true, Summary: new("hint")}),
		putTestIndex(t, db, second.ID, IndexPut{Area: "responses", Path: "resource", Kind: "file"}),
	}
	const seen = "2001-02-03T04:05:06.007Z"
	if _, err := db.Exec("UPDATE resource_index SET last_seen_at=? WHERE host_id=?", seen, first.ID); err != nil {
		t.Fatal(err)
	}
	cards[0].LastSeenAt = new(seen)
	notes := []KnowledgeEntry{
		putTestKnowledge(t, db, firstProject.ID, KnowledgePut{Title: "Historical", Body: "Body", Sources: []string{"host=" + first.Alias + "; baseUrl=" + oldURL, "same", "same"}}),
		putTestKnowledge(t, db, otherProject.ID, KnowledgePut{Title: "Other", Body: "Body", Sources: []string{"historical other URL"}}),
	}
	rawSources, err := json.MarshalIndent(notes[0].Sources, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE knowledge SET sources=? WHERE id=?", string(rawSources), notes[0].ID); err != nil {
		t.Fatal(err)
	}
	newURL := strings.Replace(endpoint.URL, "http://", "HTTP://", 1) + "/proxy/%61/__admin/zeta/api/"
	expected := oldSnapshot
	expected.BaseURL = newURL
	for range 2 {
		got, err := UpdateHostURL(ctx, db, first.Alias, newURL)
		if err != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("current/repeated update: %+v %v; want %+v", got, err, expected)
		}
	}
	other, err := UpdateHostURL(ctx, db, second.Alias, newURL)
	if err != nil || other.ID != second.ID || other.Alias != second.Alias || other.BaseURL != newURL ||
		other.ProjectID != otherProject.ID || other.ProjectName != otherProject.Name {
		t.Fatalf("unselected update: %+v %v", other, err)
	}
	expectedSettings := settings
	expectedSettings.CurrentHost = new(expected)
	checkSettings(t, db, expectedSettings)
	if oldSnapshot.BaseURL != oldURL {
		t.Fatal("already resolved snapshot changed")
	}
	hosts, err := ListHosts(ctx, db)
	if err != nil || len(hosts) != 2 || !hosts[0].Current || hosts[1].Current {
		t.Fatalf("registrations/selection changed: %+v %v", hosts, err)
	}
	for i, host := range []Host{first, second} {
		page := findTestIndex(t, db, host.ID, IndexFindOptions{})
		if !reflect.DeepEqual(page.Entries, []IndexEntry{cards[i]}) {
			t.Fatalf("index changed: %+v", page)
		}
		note := readKnowledgeFixture(t, db, host.ProjectID, notes[i].ID)
		if !reflect.DeepEqual(note, notes[i]) {
			t.Fatalf("knowledge changed: %+v", note)
		}
	}
	var storedSources string
	if err := db.QueryRow("SELECT sources FROM knowledge WHERE id=?", notes[0].ID).Scan(&storedSources); err != nil || storedSources != string(rawSources) {
		t.Fatal("historical sources were rewritten")
	}
	if requests.Load() != 0 {
		t.Fatalf("URL update caused %d HTTP calls", requests.Load())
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
	if note := readKnowledgeFixture(t, reopened, firstProject.ID, notes[0].ID); !reflect.DeepEqual(note, notes[0]) {
		t.Fatal("data changed on reopen")
	}
}

func TestUpdateHostURLValidation(t *testing.T) {
	db := settingsDB(t)
	ctx := context.Background()
	project := createTestProject(t, db)
	original, err := AddHost(ctx, db, "qa", "https://old.example/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{
		"http://127.0.0.1:8081/__admin/zeta/api",
		"https://example.test/__zeta/api",
		"https://example.test/proxy/__zeta/api/",
		"http://[::1]:8081/__admin/zeta/api",
		"HTTP://example.test/__admin/zeta/api",
		"https://example.test/proxy/%61/__zeta/api/",
	} {
		got, err := UpdateHostURL(ctx, db, "qa", url)
		if err != nil || got.BaseURL != url || got.ID != original.ID {
			t.Fatalf("valid URL %q: %+v %v", url, got, err)
		}
	}
	before, err := ResolveHost(ctx, db, new("qa"))
	if err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{
		"", "/__zeta/api", "//example.test/__zeta/api",
		"ftp://example.test/__zeta/api", "http:///__zeta/api",
		"https://example.test", "https://example.test/__zeta",
		"https://example.test/__zeta/api/extra",
		"https://example.test/__zeta/api?secret=value", "https://example.test/__zeta/api?",
		"https://example.test/__zeta/api#fragment", "https://example.test/__zeta/api#",
		"https://user:pass@example.test/__zeta/api", "https://user@example.test/__zeta/api", "https://@example.test/__zeta/api",
		"http:opaque", "https://example.test:bad/__zeta/api",
		"https://example.test:65536/__zeta/api", "https://example.test:0/__zeta/api",
		"https://example.test/%broken/__zeta/api",
	} {
		if got, err := UpdateHostURL(ctx, db, "qa", url); !errors.Is(err, ErrInvalidArgument) || got != (HostContext{}) {
			t.Fatalf("invalid URL %q: %+v %v", url, got, err)
		}
	}
	for _, alias := range []string{"", " \u2003"} {
		if _, err := UpdateHostURL(ctx, nil, alias, original.BaseURL); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid alias %q: %v", alias, err)
		}
	}
	for _, alias := range []string{"missing", "' OR 1=1 --"} {
		if _, err := UpdateHostURL(ctx, db, alias, original.BaseURL); !errors.Is(err, ErrHostNotFound) {
			t.Fatalf("unknown alias %q: %v", alias, err)
		}
	}
	after, err := ResolveHost(ctx, db, new("qa"))
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("validation changed host: %+v %v", after, err)
	}
}

func TestUpdateHostURLExactIDsAndErrors(t *testing.T) {
	db := settingsDB(t)
	ctx := context.Background()
	const projectID = int64(9007199254740993)
	if _, err := db.Exec("INSERT INTO projects(id,name) VALUES(?,?)", projectID, "Large"); err != nil {
		t.Fatal(err)
	}
	const old = "https://old.example/__zeta/api"
	if _, err := db.Exec("INSERT INTO hosts(id,project_id,alias,base_url) VALUES(?,?,?,?)", int64(math.MaxInt64), projectID, "large", old); err != nil {
		t.Fatal(err)
	}
	got, err := UpdateHostURL(ctx, db, "large", "https://new.example/__admin/zeta/api")
	if err != nil || got.ID != math.MaxInt64 || got.ProjectID != projectID {
		t.Fatalf("large IDs: %+v %v", got, err)
	}
	before := got
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := UpdateHostURL(canceled, db, "large", old); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	if _, err := db.Exec("CREATE TEMP TRIGGER reject_url BEFORE UPDATE OF base_url ON hosts BEGIN SELECT RAISE(ABORT, 'URL update rejected'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateHostURL(ctx, db, "large", old); err == nil || !strings.Contains(err.Error(), "update host URL") {
		t.Fatalf("SQLite error hidden: %v", err)
	}
	after, err := ResolveHost(ctx, db, new("large"))
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("failed update changed URL: %+v %v", after, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateHostURL(ctx, db, "large", old); err == nil {
		t.Fatal("closed DB succeeded")
	}
}
