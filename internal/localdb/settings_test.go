package localdb

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
)

func settingsDB(t *testing.T) *sql.DB {
	t.Helper()
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	db, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func updateSettings(t *testing.T, db *sql.DB, update SettingsUpdate) Settings {
	t.Helper()
	settings, err := UpdateSettings(context.Background(), db, update)
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

func checkSettings(t *testing.T, db *sql.DB, want Settings) {
	t.Helper()
	got, err := GetSettings(context.Background(), db)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("settings = %+v, %v; want %+v", got, err, want)
	}
}

func addSettingsHost(t *testing.T, db *sql.DB, alias string) HostContext {
	t.Helper()
	project, err := CreateProject(context.Background(), db, "settings "+alias)
	if err != nil {
		t.Fatal(err)
	}
	host, err := AddHost(context.Background(), db, alias, "https://"+alias+".example.test/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	return HostContext{ID: host.ID, Alias: host.Alias, BaseURL: host.BaseURL, ProjectID: host.ProjectID, ProjectName: host.ProjectName}
}

func TestSettingsPartialUpdateAndReopen(t *testing.T) {
	db := settingsDB(t)
	checkSettings(t, db, Settings{})
	first := addSettingsHost(t, db, "qa")
	second := addSettingsHost(t, db, "other")
	initial := updateSettings(t, db, SettingsUpdate{
		UsernameSet: true, Username: new("fed"),
		CurrentHostSet: true, CurrentHost: &first.Alias,
	})
	want := Settings{Username: new("fed"), CurrentHost: &first}
	if !reflect.DeepEqual(initial, want) {
		t.Fatalf("update result = %+v; want %+v", initial, want)
	}
	checkSettings(t, db, want)

	updateSettings(t, db, SettingsUpdate{UsernameSet: true, Username: new("другое имя")})
	want.Username = new("другое имя")
	checkSettings(t, db, want)
	updateSettings(t, db, SettingsUpdate{CurrentHostSet: true, CurrentHost: &second.Alias})
	want.CurrentHost = &second
	checkSettings(t, db, want)
	if unchanged := updateSettings(t, db, SettingsUpdate{}); !reflect.DeepEqual(unchanged, want) {
		t.Fatalf("empty update changed settings: %+v", unchanged)
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	checkSettings(t, reopened, want)

	updateSettings(t, reopened, SettingsUpdate{UsernameSet: true})
	want.Username = nil
	checkSettings(t, reopened, want)
	updateSettings(t, reopened, SettingsUpdate{UsernameSet: true, Username: new(".user.name")})
	want.Username = new(".user.name")
	updateSettings(t, reopened, SettingsUpdate{CurrentHostSet: true})
	want.CurrentHost = nil
	checkSettings(t, reopened, want)
	updateSettings(t, reopened, SettingsUpdate{UsernameSet: true, CurrentHostSet: true})
	checkSettings(t, reopened, Settings{})
}

func TestSettingsInvalidUpdateIsAtomic(t *testing.T) {
	db := settingsDB(t)
	first := addSettingsHost(t, db, "qa")
	second := addSettingsHost(t, db, "other")
	before := updateSettings(t, db, SettingsUpdate{
		UsernameSet: true, Username: new("before"),
		CurrentHostSet: true, CurrentHost: &first.Alias,
	})
	_, err := UpdateSettings(context.Background(), db, SettingsUpdate{
		UsernameSet: true, Username: new("after"),
		CurrentHostSet: true, CurrentHost: new("missing"),
	})
	if !errors.Is(err, ErrHostNotFound) {
		t.Fatalf("unknown currentHost: %v", err)
	}
	checkSettings(t, db, before)

	for _, username := range []string{"", " ", "\t", ".", "..", "a/b", "a\\b", "/root", "C:\\root", "user\x00name"} {
		_, err := UpdateSettings(context.Background(), db, SettingsUpdate{
			UsernameSet: true, Username: &username,
			CurrentHostSet: true, CurrentHost: &second.Alias,
		})
		if !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid username %q: %v", username, err)
		}
		checkSettings(t, db, before)
	}
	for _, alias := range []string{"", " ", "\t"} {
		_, err := UpdateSettings(context.Background(), db, SettingsUpdate{
			UsernameSet: true, Username: new("after"),
			CurrentHostSet: true, CurrentHost: &alias,
		})
		if !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid currentHost %q: %v", alias, err)
		}
		checkSettings(t, db, before)
	}
	// Вызываем ошибку после UPDATE, во время чтения результата.
	// Откат должен восстановить оба поля и строку настроек, удалённую тестовым триггером.
	if _, err := db.Exec(`CREATE TEMP TRIGGER hide_updated_settings AFTER UPDATE ON settings
        BEGIN DELETE FROM settings WHERE id = 1; END`); err != nil {
		t.Fatal(err)
	}
	_, err = UpdateSettings(context.Background(), db, SettingsUpdate{
		UsernameSet: true, Username: new("after"),
		CurrentHostSet: true, CurrentHost: &second.Alias,
	})
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected failure while reading updated settings: %v", err)
	}
	checkSettings(t, db, before)
}

func TestResolveHostSnapshot(t *testing.T) {
	db := settingsDB(t)
	ctx := context.Background()
	first := addSettingsHost(t, db, "qa")
	second := addSettingsHost(t, db, "other")
	if _, err := ResolveHost(ctx, db, nil); !errors.Is(err, ErrNoCurrentHost) {
		t.Fatalf("no selection: %v", err)
	}
	explicit, err := ResolveHost(ctx, db, &first.Alias)
	if err != nil || !reflect.DeepEqual(explicit, first) {
		t.Fatalf("explicit host without selection = %+v, %v", explicit, err)
	}
	checkSettings(t, db, Settings{})
	updateSettings(t, db, SettingsUpdate{CurrentHostSet: true, CurrentHost: &first.Alias})
	snapshot, err := ResolveHost(ctx, db, nil)
	if err != nil || !reflect.DeepEqual(snapshot, first) {
		t.Fatalf("current host = %+v, %v", snapshot, err)
	}

	updateSettings(t, db, SettingsUpdate{CurrentHostSet: true, CurrentHost: &second.Alias})
	current, err := ResolveHost(ctx, db, nil)
	if err != nil || !reflect.DeepEqual(current, second) || !reflect.DeepEqual(snapshot, first) {
		t.Fatalf("global switch altered resolved context: snapshot=%+v, current=%+v, %v", snapshot, current, err)
	}
	explicit, err = ResolveHost(ctx, db, &first.Alias)
	if err != nil || !reflect.DeepEqual(explicit, first) {
		t.Fatalf("explicit alias did not override current host: %+v, %v", explicit, err)
	}
	checkSettings(t, db, Settings{CurrentHost: &second})
	if _, err := ResolveHost(ctx, db, new("missing")); !errors.Is(err, ErrHostNotFound) {
		t.Fatalf("unknown explicit host fell back to current: %v", err)
	}
	if _, err := ResolveHost(ctx, db, new("")); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty explicit alias fell back to current: %v", err)
	}

	renamed, err := RenameHost(ctx, db, "qa", "renamed")
	if err != nil {
		t.Fatal(err)
	}
	latest, err := ResolveHost(ctx, db, &renamed.Alias)
	if err != nil || latest.ID != snapshot.ID || latest.Alias != "renamed" || !reflect.DeepEqual(snapshot, first) {
		t.Fatalf("rename altered old snapshot: %+v, %+v, %v", snapshot, latest, err)
	}
	updateSettings(t, db, SettingsUpdate{CurrentHostSet: true})
	if _, err := ResolveHost(ctx, db, nil); !errors.Is(err, ErrNoCurrentHost) {
		t.Fatalf("cleared selection: %v", err)
	}
	if explicit, err := ResolveHost(ctx, db, &second.Alias); err != nil || !reflect.DeepEqual(explicit, second) {
		t.Fatalf("explicit host after clearing selection = %+v, %v", explicit, err)
	}
}

func TestSettingsDoNotContactServerOrChangePaths(t *testing.T) {
	db := settingsDB(t)
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer endpoint.Close()
	project := createTestProject(t, db)
	host, err := AddHost(context.Background(), db, "qa", endpoint.URL+"/__zeta/api", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	workdir := t.TempDir()
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(workdir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(originalDir); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	})
	existing := filepath.Join(workdir, "mapping.json")
	if err := os.WriteFile(existing, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	updateSettings(t, db, SettingsUpdate{
		UsernameSet: true, Username: new("new-user"),
		CurrentHostSet: true, CurrentHost: &host.Alias,
	})
	if _, err := GetSettings(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveHost(context.Background(), db, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveHost(context.Background(), db, &host.Alias); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 {
		t.Fatalf("settings/resolver made %d HTTP requests", requests.Load())
	}
	for _, root := range []string{workdir, os.Getenv("ZCODE_PLUGIN_DATA")} {
		if _, err := os.Stat(filepath.Join(root, "new-user")); !os.IsNotExist(err) {
			t.Fatalf("username directory was created under %s: %v", root, err)
		}
	}
	if content, err := os.ReadFile(existing); err != nil || string(content) != "unchanged" {
		t.Fatalf("existing file changed: %q, %v", content, err)
	}
}

func TestSettingsStorageErrors(t *testing.T) {
	db := settingsDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := GetSettings(ctx, db); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled get: %v", err)
	}
	if _, err := UpdateSettings(ctx, db, SettingsUpdate{UsernameSet: true, Username: new("user")}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled update: %v", err)
	}
	for _, alias := range []*string{nil, new("qa")} {
		if _, err := ResolveHost(ctx, db, alias); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled resolve: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := GetSettings(context.Background(), db); err == nil {
		t.Fatal("closed database returned settings")
	}
	if _, err := UpdateSettings(context.Background(), db, SettingsUpdate{}); err == nil {
		t.Fatal("empty update masked closed database")
	}
	if _, err := UpdateSettings(context.Background(), db, SettingsUpdate{UsernameSet: true}); err == nil {
		t.Fatal("closed database accepted update")
	}
	if _, err := ResolveHost(context.Background(), db, nil); err == nil {
		t.Fatal("closed database resolved host")
	}
}
