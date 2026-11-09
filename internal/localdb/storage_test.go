package localdb

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDatabasePath(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	local := filepath.Join(root, "local")
	xdg := filepath.Join(root, "xdg")
	plugin := filepath.Join(root, "plugin")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", local)
	t.Setenv("XDG_DATA_HOME", xdg)

	for _, goos := range []string{"windows", "linux", "darwin"} {
		t.Run("plugin/"+goos, func(t *testing.T) {
			t.Setenv("ZCODE_PLUGIN_DATA", plugin)
			got, err := databasePath(goos)
			want := filepath.Join(plugin, "state.sqlite3")
			if err != nil || got != want {
				t.Fatalf("databasePath() = %q, %v; want %q", got, err, want)
			}
		})
	}

	tests := []struct {
		name string
		goos string
		xdg  string
		want string
	}{
		{"windows", "windows", xdg, filepath.Join(local, "ZetaAssistant", "state.sqlite3")},
		{"linux/XDG", "linux", xdg, filepath.Join(xdg, "zeta-assistant", "state.sqlite3")},
		{"linux/home", "linux", "", filepath.Join(home, ".local", "share", "zeta-assistant", "state.sqlite3")},
		{"macOS", "darwin", xdg, filepath.Join(home, "Library", "Application Support", "ZetaAssistant", "state.sqlite3")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("ZCODE_PLUGIN_DATA", "")
			t.Setenv("XDG_DATA_HOME", tt.xdg)
			got, err := databasePath(tt.goos)
			if err != nil || got != tt.want {
				t.Fatalf("databasePath() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}

	t.Run("plugin/unset", func(t *testing.T) {
		t.Setenv("ZCODE_PLUGIN_DATA", "")
		if err := os.Unsetenv("ZCODE_PLUGIN_DATA"); err != nil {
			t.Fatal(err)
		}
		got, err := databasePath("windows")
		want := filepath.Join(local, "ZetaAssistant", "state.sqlite3")
		if err != nil || got != want {
			t.Fatalf("databasePath() = %q, %v; want %q", got, err, want)
		}
	})

	t.Run("missing LOCALAPPDATA", func(t *testing.T) {
		t.Setenv("ZCODE_PLUGIN_DATA", "")
		t.Setenv("LOCALAPPDATA", "")
		if _, err := databasePath("windows"); err == nil {
			t.Fatal("expected an error for missing LOCALAPPDATA")
		}
	})
}

func TestOpen(t *testing.T) {
	name := "данные # с пробелами"
	if runtime.GOOS != "windows" {
		name += "?mode=memory"
	}
	dir := filepath.Join(t.TempDir(), name, "nested")
	t.Setenv("ZCODE_PLUGIN_DATA", dir)
	ctx := context.Background()
	db, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	path := filepath.Join(dir, "state.sqlite3")
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		t.Fatalf("database file was not created: %v", err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name NOT GLOB 'sqlite_*'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 5 {
		t.Fatalf("created %d tables; want hosts, projects, resource_index, knowledge and settings", count)
	}

	// Принудительно заменяем соединения, чтобы проверить PRAGMA на каждом из них.
	db.SetMaxIdleConns(0)
	for _, tt := range []struct {
		pragma string
		want   int
	}{
		{"foreign_keys", 1},
		{"busy_timeout", 5000},
	} {
		var got int
		if err := db.QueryRow("PRAGMA " + tt.pragma).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != tt.want {
			t.Fatalf("%s = %d; want %d", tt.pragma, got, tt.want)
		}
	}
	if _, err := db.Exec("INSERT INTO projects(id,name) VALUES (1,'test'); INSERT INTO hosts(id,project_id,alias,base_url) VALUES (42,1,'qa','http://localhost:8081/__admin/zeta/api')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE settings SET username = 'tester', current_host_id = 42 WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := db.QueryRow("PRAGMA schema_version").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.PingContext(ctx); err == nil {
		t.Fatal("closed database is still usable")
	}

	reopened, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var version int
	if err := reopened.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 1 {
		t.Fatalf("user_version = %d; want 1", version)
	}
	var after int
	if err := reopened.QueryRow("PRAGMA schema_version").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("schema changed on reopen: %d -> %d", before, after)
	}
	var username, alias, baseURL string
	var hostID int
	if err := reopened.QueryRow("SELECT s.username, s.current_host_id, h.alias, h.base_url FROM settings s JOIN hosts h ON h.id = s.current_host_id WHERE s.id = 1").Scan(&username, &hostID, &alias, &baseURL); err != nil {
		t.Fatal(err)
	}
	if username != "tester" || hostID != 42 || alias != "qa" || baseURL != "http://localhost:8081/__admin/zeta/api" {
		t.Fatalf("data changed on reopen: %q, %d, %q, %q", username, hostID, alias, baseURL)
	}
}

func TestOpenErrors(t *testing.T) {
	t.Run("data directory is a file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(path, []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ZCODE_PLUGIN_DATA", path)
		if db, err := Open(context.Background()); err == nil {
			db.Close()
			t.Fatal("expected a directory creation error")
		}
	})

	t.Run("invalid database", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "state.sqlite3")
		contents := []byte("this is not a SQLite database")
		if err := os.WriteFile(path, contents, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ZCODE_PLUGIN_DATA", dir)
		if db, err := Open(context.Background()); err == nil {
			db.Close()
			t.Fatal("expected a database initialization error")
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != string(contents) {
			t.Fatalf("invalid database was changed: %q, %v", got, err)
		}
	})
}
