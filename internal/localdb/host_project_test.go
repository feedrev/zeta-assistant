package localdb

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestSetHostProjectLifecycleAndReopen(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZCODE_PLUGIN_DATA", dir)
	ctx := context.Background()
	db, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first := createTestProject(t, db)
	second, err := CreateProject(ctx, db, "Second")
	if err != nil {
		t.Fatal(err)
	}
	initial, err := CreateProject(ctx, db, "Initial")
	if err != nil {
		t.Fatal(err)
	}
	original, err := AddHost(ctx, db, "selected", "https://selected.example/__admin/zeta/api", initial.ID)
	if err != nil {
		t.Fatal(err)
	}
	updateSettings(t, db, SettingsUpdate{UsernameSet: true, Username: new("user"), CurrentHostSet: true, CurrentHost: new("selected")})
	before, err := GetSettings(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := ResolveHost(ctx, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TEMP TABLE project_updates (host_id INTEGER);
 CREATE TEMP TRIGGER observe_project_update AFTER UPDATE OF project_id ON hosts
 BEGIN INSERT INTO project_updates VALUES (NEW.id); END;`); err != nil {
		t.Fatal(err)
	}
	var want Host
	for i, project := range []Project{first, first, second} {
		host, err := SetHostProject(ctx, db, "selected", project.ID)
		if err != nil {
			t.Fatal(err)
		}
		want = Host{ID: original.ID, Alias: "selected", BaseURL: "https://selected.example/__admin/zeta/api", Current: true, ProjectID: project.ID, ProjectName: project.Name}
		if !reflect.DeepEqual(host, want) {
			t.Fatalf("set project: %+v, want %+v", host, want)
		}
		updates := queryInt(t, db, "SELECT count(*) FROM project_updates")
		wantUpdates := 1
		if i == 2 {
			wantUpdates = 2
		}
		if updates != wantUpdates {
			t.Fatalf("updates=%d, want %d; identical assignment must not update row", updates, wantUpdates)
		}
		settings, err := GetSettings(ctx, db)
		if err != nil || *settings.Username != *before.Username || settings.CurrentHost.ID != before.CurrentHost.ID || settings.CurrentHost.Alias != before.CurrentHost.Alias || settings.CurrentHost.BaseURL != before.CurrentHost.BaseURL || settings.CurrentHost.ProjectID != project.ID || settings.CurrentHost.ProjectName != project.Name {
			t.Fatalf("settings: %+v, %v", settings, err)
		}
	}
	if snapshot.ProjectID != initial.ID || snapshot.ProjectName != initial.Name {
		t.Fatalf("old snapshot mutated: %+v", snapshot)
	}
	current, err := ResolveHost(ctx, db, nil)
	if err != nil || current.ProjectID != second.ID || current.ProjectName != second.Name {
		t.Fatalf("new context: %+v %v", current, err)
	}
	groups, err := ListProjects(ctx, db)
	if err != nil || len(groups.Projects[0].Hosts) != 0 || len(groups.Projects[1].Hosts) != 1 || groups.Projects[1].Hosts[0].ID != original.ID {
		t.Fatalf("groups: %+v %v", groups, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hosts, err := ListHosts(ctx, db)
	if err != nil || len(hosts) != 1 || !reflect.DeepEqual(hosts[0], want) {
		t.Fatalf("reopen: %+v %v", hosts, err)
	}
	if queryInt(t, db, "PRAGMA user_version") != 1 || queryInt(t, db, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT GLOB 'sqlite_*'") != 5 || queryInt(t, db, `SELECT "notnull" FROM pragma_table_info('hosts') WHERE name='project_id'`) != 1 {
		t.Fatal("assignment changed strict schema")
	}
}

func TestSetHostProjectErrorsAndRollback(t *testing.T) {
	db := settingsDB(t)
	ctx := context.Background()
	first := createTestProject(t, db)
	second, err := CreateProject(ctx, db, "Second")
	if err != nil {
		t.Fatal(err)
	}
	original, err := AddHost(ctx, db, "qa", "https://qa.example/__zeta/api", first.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		alias string
		id    int64
		want  error
	}{
		{"missing", first.ID, ErrHostNotFound},
		{" qa ", first.ID, ErrHostNotFound},
		{"qa", 999, ErrProjectNotFound},
		{"qa", 0, ErrInvalidArgument},
		{"qa", -1, ErrInvalidArgument},
		{"", first.ID, ErrInvalidArgument},
		{" \u2003", first.ID, ErrInvalidArgument},
	} {
		if _, err := SetHostProject(ctx, db, tt.alias, tt.id); !errors.Is(err, tt.want) {
			t.Fatalf("set(%q,%d): %v, want %v", tt.alias, tt.id, err, tt.want)
		}
	}
	if _, err := db.Exec(`CREATE TEMP TRIGGER reject_project_update AFTER UPDATE OF project_id ON hosts
 BEGIN SELECT RAISE(ABORT, 'test project write failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err := SetHostProject(ctx, db, "qa", second.ID); err == nil {
		t.Fatal("expected update failure")
	}
	hosts, err := ListHosts(ctx, db)
	if err != nil || !reflect.DeepEqual(hosts, []Host{original}) {
		t.Fatalf("failed assignment changed state: %+v %v", hosts, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := SetHostProject(canceled, db, "qa", first.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled assignment: %v", err)
	}
	db.Close()
	if _, err := SetHostProject(ctx, db, "qa", first.ID); err == nil {
		t.Fatal("closed database accepted assignment")
	}
}

func TestConcurrentSetHostProject(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZCODE_PLUGIN_DATA", dir)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	firstDB, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer firstDB.Close()
	secondDB, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer secondDB.Close()
	first := createTestProject(t, firstDB)
	second, err := CreateProject(ctx, firstDB, "Second")
	if err != nil {
		t.Fatal(err)
	}
	original, err := AddHost(ctx, firstDB, "selected", "https://selected.example/__admin/zeta/api", first.ID)
	if err != nil {
		t.Fatal(err)
	}
	updateSettings(t, firstDB, SettingsUpdate{CurrentHostSet: true, CurrentHost: new("selected")})
	for _, targets := range [][2]int64{{first.ID, second.ID}, {first.ID, first.ID}, {second.ID, first.ID}} {
		start := make(chan struct{})
		type assignment struct {
			host   Host
			err    error
			target int64
		}
		results := make(chan assignment, 2)
		for i, db := range []*sql.DB{firstDB, secondDB} {
			go func() {
				<-start
				host, err := SetHostProject(ctx, db, "selected", targets[i])
				results <- assignment{host, err, targets[i]}
			}()
		}
		close(start)
		for range 2 {
			result := <-results
			if result.err != nil || result.host.ID != original.ID || !result.host.Current || result.host.ProjectID != result.target {
				t.Fatalf("concurrent assignment: %+v", result)
			}
			wantName := first.Name
			if result.target == second.ID {
				wantName = second.Name
			}
			if result.host.ProjectName != wantName {
				t.Fatalf("mixed project snapshot: %+v", result)
			}
		}
		current, err := ResolveHost(ctx, firstDB, nil)
		if err != nil || current.ID != original.ID || (current.ProjectID != first.ID && current.ProjectID != second.ID) {
			t.Fatalf("final concurrent state: %+v %v", current, err)
		}
	}
}
