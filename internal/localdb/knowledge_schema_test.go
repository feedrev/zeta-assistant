package localdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const (
	knowledgeFixtureTime   = "2026-11-04T10:00:00.007Z"
	knowledgeFixtureInsert = "INSERT INTO knowledge(project_id,area,path,title,body,sources,updated_at) VALUES(?,?,?,?,?,?,?)"
)

func TestKnowledgeSchema(t *testing.T) {
	db := settingsDB(t)
	rows, err := db.Query("PRAGMA table_info(knowledge)")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type column struct {
		name, kind  string
		notNull, pk int
	}
	var got []column
	for rows.Next() {
		var cid int
		var item column
		var defaultValue any
		if err := rows.Scan(&cid, &item.name, &item.kind, &item.notNull, &defaultValue, &item.pk); err != nil {
			t.Fatal(err)
		}
		if defaultValue != nil {
			t.Fatalf("unexpected default for %s: %v", item.name, defaultValue)
		}
		got = append(got, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []column{
		{"id", "INTEGER", 0, 1},
		{"project_id", "INTEGER", 1, 0},
		{"area", "TEXT", 0, 0},
		{"path", "TEXT", 0, 0},
		{"title", "TEXT", 1, 0},
		{"body", "TEXT", 1, 0},
		{"sources", "TEXT", 1, 0},
		{"updated_at", "TEXT", 1, 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("columns: %+v; want %+v", got, want)
	}
	if queryInt(t, db, "PRAGMA user_version") != 1 {
		t.Fatal("schema version changed")
	}
	if queryInt(t, db, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT GLOB 'sqlite_*'") != 5 {
		t.Fatal("expected five application tables")
	}
	if queryInt(t, db, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='sqlite_sequence'") != 1 {
		t.Fatal("missing SQLite sequence table")
	}
	if queryInt(t, db, `SELECT count(*) FROM pragma_foreign_key_list('knowledge') WHERE "from"='project_id' AND "table"='projects' AND "to"='id'`) != 1 {
		t.Fatal("missing project foreign key")
	}
	if queryInt(t, db, `SELECT count(*) FROM pragma_index_list('knowledge') i WHERE i."unique"=0 AND i.partial=0 AND (SELECT group_concat(name,',') FROM pragma_index_info(i.name))='project_id'`) != 1 {
		t.Fatal("missing ordinary project index")
	}
	if queryInt(t, db, "SELECT count(*) FROM sqlite_schema WHERE name='knowledge' AND instr(upper(sql),'INTEGER PRIMARY KEY AUTOINCREMENT')>0") != 1 {
		t.Fatal("id is not INTEGER PRIMARY KEY AUTOINCREMENT")
	}
	if queryInt(t, db, "SELECT count(*) FROM knowledge") != 0 {
		t.Fatal("new knowledge table must be empty")
	}
}

func TestKnowledgeSchemaConstraintsAndJSON(t *testing.T) {
	db := settingsDB(t)
	project := createTestProject(t, db)
	sources := []string{"host=dev01; area=scenarios; path=pay/a%_\\Ж.json", "со слов пользователя", "со слов пользователя", "quote: \"; line:\nnext"}
	rawSources, err := json.Marshal(sources)
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range []struct{ area, path any }{
		{nil, nil},
		{"scenarios", nil},
		{"responses", nil},
		{"scenarios", "pay/mappings/a.json"},
		{"responses", "a/   "},
	} {
		if _, err := db.Exec(knowledgeFixtureInsert, project.ID, pair.area, pair.path, "Заголовок", "Текст", string(rawSources), knowledgeFixtureTime); err != nil {
			t.Fatalf("valid area/path %v/%v: %v", pair.area, pair.path, err)
		}
	}
	result, err := db.Exec("INSERT INTO knowledge(project_id,title,body,sources,updated_at) VALUES(?,?,?,?,?)", project.ID, "Проект", "Без ресурса", string(rawSources), knowledgeFixtureTime)
	if err != nil {
		t.Fatal(err)
	}
	id, err := result.LastInsertId()
	if err != nil || id <= 0 {
		t.Fatalf("generated id %d: %v", id, err)
	}
	var area, path *string
	var stored, storageType, date string
	if err := db.QueryRow("SELECT area,path,sources,typeof(sources),updated_at FROM knowledge WHERE id=?", id).Scan(&area, &path, &stored, &storageType, &date); err != nil {
		t.Fatal(err)
	}
	var decoded []string
	if err := json.Unmarshal([]byte(stored), &decoded); err != nil || !reflect.DeepEqual(decoded, sources) || storageType != "text" || area != nil || path != nil || date != knowledgeFixtureTime {
		t.Fatalf("single JSON column roundtrip: %q %q %v %v %v", stored, storageType, area, path, err)
	}
	invalid := []struct {
		name                                            string
		project, area, path, title, body, sources, date any
	}{
		{"NULL project", nil, nil, nil, "Title", "Body", string(rawSources), knowledgeFixtureTime},
		{"unknown project", 999, nil, nil, "Title", "Body", string(rawSources), knowledgeFixtureTime},
		{"invalid area", project.ID, "other", nil, "Title", "Body", string(rawSources), knowledgeFixtureTime},
		{"empty area", project.ID, "", nil, "Title", "Body", string(rawSources), knowledgeFixtureTime},
		{"case-sensitive area", project.ID, "Scenarios", nil, "Title", "Body", string(rawSources), knowledgeFixtureTime},
		{"path without area", project.ID, nil, "pay/a", "Title", "Body", string(rawSources), knowledgeFixtureTime},
		{"empty path", project.ID, "responses", "", "Title", "Body", string(rawSources), knowledgeFixtureTime},
		{"NULL title", project.ID, nil, nil, nil, "Body", string(rawSources), knowledgeFixtureTime},
		{"NULL body", project.ID, nil, nil, "Title", nil, string(rawSources), knowledgeFixtureTime},
		{"NULL sources", project.ID, nil, nil, "Title", "Body", nil, knowledgeFixtureTime},
		{"malformed JSON sources", project.ID, nil, nil, "Title", "Body", "[", knowledgeFixtureTime},
		{"object sources", project.ID, nil, nil, "Title", "Body", "{}", knowledgeFixtureTime},
		{"string sources", project.ID, nil, nil, "Title", "Body", `"source"`, knowledgeFixtureTime},
		{"JSON null sources", project.ID, nil, nil, "Title", "Body", "null", knowledgeFixtureTime},
		{"NULL date", project.ID, nil, nil, "Title", "Body", string(rawSources), nil},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.Exec(knowledgeFixtureInsert, tc.project, tc.area, tc.path, tc.title, tc.body, tc.sources, tc.date); err == nil {
				t.Fatal("expected schema constraint error")
			}
		})
	}
	required := []string{"project_id", "title", "body", "sources", "updated_at"}
	values := []any{project.ID, "Title", "Body", string(rawSources), knowledgeFixtureTime}
	for i, missing := range required {
		var columns []string
		var args []any
		for j, name := range required {
			if i != j {
				columns = append(columns, name)
				args = append(args, values[j])
			}
		}
		query := "INSERT INTO knowledge(" + strings.Join(columns, ",") + ") VALUES(" + strings.TrimSuffix(strings.Repeat("?,", len(args)), ",") + ")"
		if _, err := db.Exec(query, args...); err == nil {
			t.Fatalf("missing %s accepted", missing)
		}
		if _, err := db.Exec("UPDATE knowledge SET "+missing+"=NULL WHERE id=?", id); err == nil {
			t.Fatalf("NULL update for %s accepted", missing)
		}
	}
	if _, err := db.Exec("INSERT INTO knowledge(id,project_id,title,body,sources,updated_at) VALUES(?,?,?,?,?,?)", id, project.ID, "Duplicate", "Body", string(rawSources), knowledgeFixtureTime); err == nil {
		t.Fatal("duplicate primary key accepted")
	}
	if _, err := db.Exec("UPDATE knowledge SET path='without-area' WHERE id=?", id); err == nil {
		t.Fatal("path without area accepted on UPDATE")
	}
	if _, err := db.Exec("UPDATE knowledge SET area='responses',path='valid' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE knowledge SET area=NULL WHERE id=?", id); err == nil {
		t.Fatal("NULL area accepted for an existing path")
	}
}

func TestKnowledgeSequenceAndForeignKeys(t *testing.T) {
	db := settingsDB(t)
	project := createTestProject(t, db)
	insert := func(db *sql.DB) int64 {
		t.Helper()
		result, err := db.Exec("INSERT INTO knowledge(project_id,title,body,sources,updated_at) VALUES(?,?,?,?,?)", project.ID, "Title", "Body", `["source"]`, knowledgeFixtureTime)
		if err != nil {
			t.Fatal(err)
		}
		id, err := result.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := insert(db)
	highest := insert(db)
	if first <= 0 || highest <= first {
		t.Fatalf("generated IDs: %d %d", first, highest)
	}
	if _, err := db.Exec("DELETE FROM knowledge WHERE id=?", highest); err != nil {
		t.Fatal(err)
	}
	next := insert(db)
	if next <= highest {
		t.Fatalf("deleted highest ID reused: %d <= %d", next, highest)
	}
	if _, err := db.Exec("DELETE FROM knowledge"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	afterReopen := insert(reopened)
	if afterReopen <= next {
		t.Fatalf("empty table/reopen reset sequence: %d <= %d", afterReopen, next)
	}
	reopened.SetMaxIdleConns(0)
	if _, err := reopened.Exec("DELETE FROM projects WHERE id=?", project.ID); err == nil {
		t.Fatal("deleted project referenced only by knowledge")
	}
	if _, err := reopened.Exec("UPDATE knowledge SET project_id=999 WHERE id=?", afterReopen); err == nil {
		t.Fatal("FK allowed reassignment to missing project")
	}
	if _, err := reopened.Exec("INSERT INTO knowledge(project_id,title,body,sources,updated_at) VALUES(999,'Title','Body','[]',?)", knowledgeFixtureTime); err == nil {
		t.Fatal("replacement connection lost foreign keys")
	}
}

func TestKnowledgeWithFiveTablesAndReopen(t *testing.T) {
	db, first, second := indexFixture(t)
	ctx := context.Background()
	sources := []string{"host=first; area=scenarios; path=pay/mappings/a.json; observedAt=2026-11-04T10:00:00.007Z", "со слов пользователя"}
	rawSources, err := json.Marshal(sources)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(knowledgeFixtureInsert, first.ProjectID, "scenarios", "pay/mappings/a.json", "Заголовок", "Текст знания", string(rawSources), knowledgeFixtureTime); err != nil {
		t.Fatal(err)
	}
	card := putTestIndex(t, db, first.ID, IndexPut{Area: "scenarios", Path: "pay/mappings/a.json", Kind: "mapping", SummarySet: true, Summary: new("hint")})
	updateSettings(t, db, SettingsUpdate{UsernameSet: true, Username: new("user"), CurrentHostSet: true, CurrentHost: &first.Alias})
	otherProject, err := CreateProject(ctx, db, "Other")
	if err != nil {
		t.Fatal(err)
	}
	// Обе регистрации уходят из проекта записи, но сама запись остаётся в нём.
	for _, host := range []Host{first, second} {
		if _, err := SetHostProject(ctx, db, host.Alias, otherProject.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("DELETE FROM hosts WHERE id=?", second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM projects WHERE id=?", first.ProjectID); err == nil {
		t.Fatal("knowledge's project was deleted after its last host left")
	}
	var owner int64
	var storedSources string
	if err := db.QueryRow("SELECT project_id,sources FROM knowledge").Scan(&owner, &storedSources); err != nil || owner != first.ProjectID || storedSources != string(rawSources) {
		t.Fatalf("knowledge moved or sources rewritten: %d %q %v", owner, storedSources, err)
	}
	if queryInt(t, db, "SELECT count(*) FROM projects") != 2 || queryInt(t, db, "SELECT count(*) FROM hosts") != 1 || queryInt(t, db, "SELECT count(*) FROM settings") != 1 || queryInt(t, db, "SELECT count(*) FROM resource_index") != 1 || queryInt(t, db, "SELECT count(*) FROM knowledge") != 1 {
		t.Fatal("five-table state changed unexpectedly")
	}
	settings, err := GetSettings(ctx, db)
	if err != nil {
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
	checkSettings(t, reopened, settings)
	page := findTestIndex(t, reopened, first.ID, IndexFindOptions{})
	if !reflect.DeepEqual(page.Entries, []IndexEntry{card}) {
		t.Fatalf("index changed on reopen: %+v", page)
	}
	var id int64
	var area, path, title, body, date string
	if err := reopened.QueryRow("SELECT id,project_id,area,path,title,body,sources,updated_at FROM knowledge").Scan(&id, &owner, &area, &path, &title, &body, &storedSources, &date); err != nil {
		t.Fatal(err)
	}
	if id <= 0 || owner != first.ProjectID || area != "scenarios" || path != card.Path || title != "Заголовок" || body != "Текст знания" || storedSources != string(rawSources) || date != knowledgeFixtureTime {
		t.Fatalf("knowledge changed on reopen: id=%d project=%d area=%s path=%s title=%s body=%s sources=%s date=%s", id, owner, area, path, title, body, storedSources, date)
	}
	removed, err := RemoveIndex(ctx, reopened, first.ID, card.Area, card.Path)
	if err != nil || !removed {
		t.Fatalf("remove index: %v %v", removed, err)
	}
	if queryInt(t, reopened, "SELECT count(*) FROM knowledge") != 1 {
		t.Fatal("index deletion removed knowledge")
	}
}
