package localdb

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func createTestProject(t *testing.T, db *sql.DB) Project {
	t.Helper()
	project, err := CreateProject(context.Background(), db, "test")
	if err != nil {
		t.Fatal(err)
	}
	return project
}

func TestProjectLifecycleAndGrouping(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZCODE_PLUGIN_DATA", dir)
	ctx := context.Background()
	db, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	initial, err := ListProjects(ctx, db)
	if err != nil || initial.Projects == nil || len(initial.Projects) != 0 {
		t.Fatalf("empty grouping: %+v, %v", initial, err)
	}
	first, err := CreateProject(ctx, db, "Project")
	if err != nil {
		t.Fatal(err)
	}
	empty, err := CreateProject(ctx, db, "Empty")
	if err != nil {
		t.Fatal(err)
	}
	host, err := AddHost(ctx, db, "new", "https://new.example/__zeta/api", first.ID)
	if err != nil {
		t.Fatal(err)
	}
	other, err := AddHost(ctx, db, "another", "https://other.example/__zeta/api", first.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = UpdateSettings(ctx, db, SettingsUpdate{CurrentHostSet: true, CurrentHost: new("new")})
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := RenameProject(ctx, db, first.ID, "Новое имя")
	if err != nil || renamed.ID != first.ID || renamed.Name != "Новое имя" {
		t.Fatalf("rename: %+v, %v", renamed, err)
	}
	same, err := RenameProject(ctx, db, first.ID, renamed.Name)
	if err != nil || same != renamed {
		t.Fatalf("rename to self: %+v, %v", same, err)
	}
	grouped, err := ListProjects(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	want := []ProjectHosts{{ID: first.ID, Name: renamed.Name, Hosts: []ProjectHost{
		{ID: host.ID, Alias: host.Alias, BaseURL: host.BaseURL, Current: true},
		{ID: other.ID, Alias: other.Alias, BaseURL: other.BaseURL},
	}}, {ID: empty.ID, Name: empty.Name, Hosts: []ProjectHost{}}}
	if !reflect.DeepEqual(grouped.Projects, want) {
		t.Fatalf("grouping: %+v, want %+v", grouped, want)
	}
	settings, err := GetSettings(ctx, db)
	if err != nil || settings.CurrentHost.ID != host.ID || settings.CurrentHost.ProjectName != renamed.Name || settings.CurrentHost.ProjectID != first.ID {
		t.Fatalf("settings project: %+v, %v", settings, err)
	}
	hosts, err := ListHosts(ctx, db)
	if err != nil || hosts[0].ProjectID != first.ID || hosts[0].ProjectName != renamed.Name {
		t.Fatalf("host metadata: %+v, %v", hosts, err)
	}
}

func TestProjectNamesAndHostProjectValidation(t *testing.T) {
	db := settingsDB(t)
	ctx := context.Background()
	for _, name := range []string{"Name", "name", " Name ", "é", "e\u0301", strings.Repeat("😀", 128), "x'); DROP TABLE projects; --"} {
		project, err := CreateProject(ctx, db, name)
		if err != nil || project.ID <= 0 || project.Name != name {
			t.Fatalf("name changed/rejected: %q %+v %v", name, project, err)
		}
	}
	if _, err := CreateProject(ctx, db, "Name"); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("duplicate: %v", err)
	}
	for _, name := range []string{"", " ", "\t\n", "\u2003", strings.Repeat("😀", 129), strings.Repeat("a", 129)} {
		if _, err := CreateProject(ctx, db, name); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid create name %q: %v", name, err)
		}
		if _, err := RenameProject(ctx, db, 1, name); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid rename name %q: %v", name, err)
		}
	}
	if _, err := RenameProject(ctx, db, 2, "Name"); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("rename collision: %v", err)
	}
	if _, err := RenameProject(ctx, db, 999, "Other"); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("missing project: %v", err)
	}
	for _, id := range []int64{0, -1} {
		if _, err := RenameProject(ctx, db, id, "Other"); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid ID: %v", err)
		}
		if _, err := AddHost(ctx, db, "bad", "https://example.test/__zeta/api", id); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid host project ID: %v", err)
		}
	}
	if _, err := AddHost(ctx, db, "bad", "https://example.test/__zeta/api", 999); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("unknown host project: %v", err)
	}
	if queryInt(t, db, "SELECT count(*) FROM hosts") != 0 {
		t.Fatal("failed add created a host")
	}
	if _, err := db.Exec("INSERT INTO hosts (alias,base_url,project_id) VALUES ('bad','https://example.test/__zeta/api',999)"); err == nil {
		t.Fatal("project FK not enforced")
	}
}

func TestProjectStorageFailures(t *testing.T) {
	db := settingsDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CreateProject(ctx, db, "test"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled create: %v", err)
	}
	if _, err := RenameProject(ctx, db, 1, "test"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled rename: %v", err)
	}
	if _, err := ListProjects(ctx, db); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled list: %v", err)
	}
	db.Close()
	if _, err := CreateProject(context.Background(), db, "test"); err == nil {
		t.Fatal("closed DB accepted create")
	}
	if _, err := RenameProject(context.Background(), db, 1, "test"); err == nil {
		t.Fatal("closed DB accepted rename")
	}
	if _, err := ListProjects(context.Background(), db); err == nil {
		t.Fatal("closed DB returned projects")
	}
}
