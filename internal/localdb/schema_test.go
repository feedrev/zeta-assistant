package localdb

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openRawDatabase(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func queryInt(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var value int
	if err := db.QueryRow(query).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestInitialSchema(t *testing.T) {
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	db, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if version := queryInt(t, db, "PRAGMA user_version"); version != 1 {
		t.Fatalf("user_version = %d; want 1", version)
	}
	var tables string
	if err := db.QueryRow("SELECT group_concat(name, ',') FROM (SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT GLOB 'sqlite_*' ORDER BY name)").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != "hosts,knowledge,projects,resource_index,settings" {
		t.Fatalf("tables = %q; want hosts,knowledge,projects,resource_index,settings", tables)
	}
	if count := queryInt(t, db, "SELECT count(*) FROM projects"); count != 0 {
		t.Fatalf("initial projects count = %d", count)
	}
	if count := queryInt(t, db, "SELECT count(*) FROM hosts"); count != 0 {
		t.Fatalf("initial hosts count = %d; want 0", count)
	}
	if count := queryInt(t, db, "SELECT count(*) FROM settings"); count != 1 {
		t.Fatalf("initial settings count = %d; want 1", count)
	}
	var id int
	var username sql.NullString
	var currentHost sql.NullInt64
	if err := db.QueryRow("SELECT id, username, current_host_id FROM settings").Scan(&id, &username, &currentHost); err != nil {
		t.Fatal(err)
	}
	if id != 1 || username.Valid || currentHost.Valid {
		t.Fatalf("initial settings = %d, %+v, %+v; want 1, NULL, NULL", id, username, currentHost)
	}
}

func TestSchemaConstraints(t *testing.T) {
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	db, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO projects (id,name) VALUES (1,'test'); INSERT INTO hosts (id,project_id,alias,base_url) VALUES (10,1,'qa','http://localhost:8081/__admin/zeta/api')"); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name  string
		query string
	}{
		{"missing project", "INSERT INTO hosts(alias,base_url) VALUES ('no-project','http://localhost/api')"},
		{"NULL project", "INSERT INTO hosts(project_id,alias,base_url) VALUES (NULL,'null-project','http://localhost/api')"},
		{"unknown project", "INSERT INTO hosts(project_id,alias,base_url) VALUES (999,'unknown-project','http://localhost/api')"},
		{"duplicate project name", "INSERT INTO projects(name) VALUES ('test')"},
		{"NULL project name", "INSERT INTO projects(name) VALUES (NULL)"},
		{"empty project name", "INSERT INTO projects(name) VALUES ('')"},
		{"delete referenced project", "DELETE FROM projects WHERE id=1"},
		{"duplicate alias", "INSERT INTO hosts (project_id,alias,base_url) VALUES (1,'qa','http://other/api')"},
		{"empty alias", "INSERT INTO hosts (project_id,alias,base_url) VALUES (1,'','http://localhost/api')"},
		{"NULL alias", "INSERT INTO hosts (project_id,base_url) VALUES (1,'http://localhost/api')"},
		{"NULL URL", "INSERT INTO hosts (project_id,alias) VALUES (1,'other')"},
		{"empty URL", "INSERT INTO hosts (project_id,alias,base_url) VALUES (1,'other','')"},
		{"duplicate settings", "INSERT INTO settings (id) VALUES (1)"},
		{"other settings id", "INSERT INTO settings (id) VALUES (2)"},
		{"change settings id", "UPDATE settings SET id = 2"},
		{"unknown host", "UPDATE settings SET current_host_id = 999 WHERE id = 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := db.Exec(tt.query); err == nil {
				t.Fatal("expected a constraint error")
			}
		})
	}

	if _, err := db.Exec("UPDATE settings SET current_host_id = 10 WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	// Проверяем FK и после замены физического соединения.
	db.SetMaxIdleConns(0)
	if _, err := db.Exec("DELETE FROM hosts WHERE id = 10"); err == nil {
		t.Fatal("deleted a host still referenced by settings")
	}
	if _, err := db.Exec("UPDATE settings SET current_host_id = NULL WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM hosts WHERE id = 10"); err != nil {
		t.Fatal(err)
	}
}

func TestUnsupportedSchemaRejectedWithoutChanges(t *testing.T) {
	for _, tt := range []struct {
		name   string
		schema string
	}{
		{"unversioned nonempty", "CREATE TABLE keep (value TEXT); INSERT INTO keep VALUES ('untouched')"},
		{"unknown version", "CREATE TABLE keep (value TEXT); INSERT INTO keep VALUES ('untouched'); PRAGMA user_version=2"},
		{"wrong structure at current version", "CREATE TABLE keep (value TEXT); INSERT INTO keep VALUES ('untouched'); PRAGMA user_version=1"},
		{"nullable knowledge project", strings.Replace(initialSchema, "project_id INTEGER NOT NULL REFERENCES projects(id),\n    area", "project_id INTEGER REFERENCES projects(id),\n    area", 1) + "PRAGMA user_version=1"},
		{"missing knowledge FK", strings.Replace(initialSchema, "project_id INTEGER NOT NULL REFERENCES projects(id),\n    area", "project_id INTEGER NOT NULL,\n    area", 1) + "PRAGMA user_version=1"},
		{"required knowledge area", strings.Replace(initialSchema, "area TEXT CHECK", "area TEXT NOT NULL CHECK", 1) + "PRAGMA user_version=1"},
		{"missing knowledge", strings.Split(initialSchema, "CREATE TABLE knowledge")[0] + "PRAGMA user_version=1"},
		{"missing knowledge autoincrement", strings.Replace(initialSchema, "INTEGER PRIMARY KEY AUTOINCREMENT", "INTEGER PRIMARY KEY", 1) + "PRAGMA user_version=1"},
		{"missing knowledge index", strings.Replace(initialSchema, "CREATE INDEX knowledge_project_id ON knowledge(project_id);", "", 1) + "PRAGMA user_version=1"},
		{"nullable knowledge body", strings.Replace(initialSchema, "body TEXT NOT NULL", "body TEXT", 1) + "PRAGMA user_version=1"},
		{"unexpected application table", initialSchema + "CREATE TABLE extra(value TEXT); PRAGMA user_version=1"},
		{"missing resource index", strings.Split(initialSchema, "CREATE TABLE resource_index")[0] + "PRAGMA user_version=1"},
		{"nullable project", strings.Replace(initialSchema, "project_id INTEGER NOT NULL", "project_id INTEGER", 1) + "PRAGMA user_version=1"},
		{"missing unique name", strings.Replace(initialSchema, "name TEXT NOT NULL UNIQUE", "name TEXT NOT NULL", 1) + "PRAGMA user_version=1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("ZCODE_PLUGIN_DATA", dir)
			raw := openRawDatabase(t, dir)
			if _, err := raw.Exec(tt.schema); err != nil {
				t.Fatal(err)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "state.sqlite3")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			db, err := Open(context.Background())
			if db != nil {
				db.Close()
				t.Fatal("unsupported schema returned a database")
			}
			if err == nil || !strings.Contains(err.Error(), "unsupported database schema") {
				t.Fatalf("expected unsupported schema error: %v", err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("unsupported database file changed")
			}
		})
	}
}

func TestInitializationLockTimeout(t *testing.T) {
	dir := t.TempDir()
	locker := openRawDatabase(t, dir)
	conn, err := locker.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")

	contender := openRawDatabase(t, dir)
	// Сокращаем тайм-аут только этого тестового соединения; Open по-прежнему использует 5000 мс.
	if _, err := contender.Exec("PRAGMA busy_timeout = 50"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := initialize(ctx, contender); err == nil {
		t.Fatal("initialization succeeded while another connection held the write lock")
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("busy timeout did not finish before the context deadline: %v", err)
	}
	if version := queryInt(t, contender, "PRAGMA user_version"); version != 0 {
		t.Fatalf("locked initialization changed user_version to %d", version)
	}
	if count := queryInt(t, contender, "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name NOT GLOB 'sqlite_*'"); count != 0 {
		t.Fatal("locked initialization created tables")
	}
}

func TestConcurrentInitialization(t *testing.T) {
	const helperEnv = "ZETA_STORAGE_INITIALIZATION_HELPER"
	if os.Getenv(helperEnv) == "1" {
		fmt.Println("ready")
		var signal string
		if _, err := fmt.Fscan(os.Stdin, &signal); err != nil || signal != "start" {
			t.Fatalf("invalid start signal: %q, %v", signal, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		db, err := Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if version := queryInt(t, db, "PRAGMA user_version"); version != 1 {
			t.Fatalf("user_version = %d; want 1", version)
		}
		if count := queryInt(t, db, "SELECT count(*) FROM settings"); count != 1 {
			t.Fatalf("settings count = %d; want 1", count)
		}
		return
	}

	dir := t.TempDir()
	t.Setenv("ZCODE_PLUGIN_DATA", dir)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var helpers [2]struct {
		cmd    *exec.Cmd
		input  io.WriteCloser
		output *bufio.Reader
		stderr bytes.Buffer
	}
	for i := range helpers {
		helper := &helpers[i]
		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestConcurrentInitialization$")
		cmd.Env = append(os.Environ(), helperEnv+"=1")
		cmd.Stderr = &helper.stderr
		output, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		helper.output = bufio.NewReader(output)
		helper.input, err = cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		helper.cmd = cmd
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			helper.input.Close()
			if cmd.ProcessState == nil {
				cmd.Process.Kill()
				cmd.Wait()
			}
		})
	}
	// Оба независимых процесса должны быть готовы до первого вызова Open.
	for i := range helpers {
		line, err := helpers[i].output.ReadString('\n')
		if err != nil || line != "ready\n" {
			t.Fatalf("helper %d readiness = %q, %v", i, line, err)
		}
	}
	for i := range helpers {
		if _, err := fmt.Fprintln(helpers[i].input, "start"); err != nil {
			t.Fatal(err)
		}
		helpers[i].input.Close()
	}
	for i := range helpers {
		output, err := io.ReadAll(helpers[i].output)
		if err != nil {
			t.Fatal(err)
		}
		if err := helpers[i].cmd.Wait(); err != nil {
			t.Fatalf("helper %d: %v\nstdout: %s\nstderr: %s", i, err, output, helpers[i].stderr.String())
		}
	}

	db, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if count := queryInt(t, db, "SELECT count(*) FROM settings"); count != 1 {
		t.Fatalf("settings count = %d; want 1", count)
	}
	if count := queryInt(t, db, "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name NOT GLOB 'sqlite_*'"); count != 5 {
		t.Fatalf("table count = %d; want 5", count)
	}
}
