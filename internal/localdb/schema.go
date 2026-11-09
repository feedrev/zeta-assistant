package localdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

const schemaVersion = 1

const initialSchema = `
CREATE TABLE projects (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE CHECK (name <> '')
);
CREATE TABLE hosts (
    id INTEGER PRIMARY KEY,
    project_id INTEGER NOT NULL REFERENCES projects(id),
    alias TEXT NOT NULL UNIQUE CHECK (alias <> ''),
    base_url TEXT NOT NULL CHECK (base_url <> '')
);
CREATE INDEX hosts_project_id ON hosts(project_id);
CREATE TABLE settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    username TEXT,
    current_host_id INTEGER REFERENCES hosts(id)
);
INSERT INTO settings (id, username, current_host_id) VALUES (1, NULL, NULL);
CREATE TABLE resource_index (
    host_id INTEGER NOT NULL REFERENCES hosts(id),
    area TEXT NOT NULL CHECK (area IN ('scenarios', 'responses')),
    path TEXT NOT NULL CHECK (path <> ''),
    kind TEXT NOT NULL CHECK (kind IN ('scenario', 'mapping', 'file', 'directory')),
    summary TEXT,
    updated_at TEXT NOT NULL,
    last_seen_at TEXT,
    PRIMARY KEY (host_id, area, path),
    CHECK (area = 'scenarios' OR kind IN ('file', 'directory'))
);
CREATE TABLE knowledge (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id),
    area TEXT CHECK (area IN ('scenarios', 'responses')),
    path TEXT CHECK (path <> ''),
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    sources TEXT NOT NULL CHECK (json_valid(sources) AND json_type(sources) = 'array'),
    updated_at TEXT NOT NULL,
    CHECK (path IS NULL OR area IS NOT NULL)
);
CREATE INDEX knowledge_project_id ON knowledge(project_id);
`

// initialize создаёт только пустую БД; существующие неподдерживаемые схемы не меняются.
func initialize(ctx context.Context, db *sql.DB) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("connect for schema initialization: %w", err)
	}
	defer conn.Close()
	var version int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version == schemaVersion {
		return validateSchema(ctx, conn)
	}
	if version != 0 {
		return fmt.Errorf("unsupported database schema version %d (supported: %d)", version, schemaVersion)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("lock for schema initialization: %w", err)
	}
	defer func() {
		if err != nil {
			if _, rollbackErr := conn.ExecContext(context.Background(), "ROLLBACK"); rollbackErr != nil {
				err = errors.Join(err, fmt.Errorf("rollback schema initialization: %w", rollbackErr))
			}
		}
	}()

	// Пока процесс ждал блокировку, другой процесс мог инициализировать файл.
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("recheck schema version: %w", err)
	}
	switch version {
	case 0:
		var objects int
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name NOT GLOB 'sqlite_*'").Scan(&objects); err != nil {
			return fmt.Errorf("inspect empty database: %w", err)
		}
		if objects != 0 {
			return fmt.Errorf("unsupported database schema: unversioned database is not empty")
		}
		if _, err := conn.ExecContext(ctx, initialSchema); err != nil {
			return fmt.Errorf("create initial schema: %w", err)
		}
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
			return fmt.Errorf("set schema version: %w", err)
		}
	case schemaVersion:
		if err := validateSchema(ctx, conn); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported database schema version %d (supported: %d)", version, schemaVersion)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit schema initialization: %w", err)
	}
	return nil
}

// Одной версии недостаточно: проверяем наличие таблиц и обязательной связи с проектом.
// Проверка читает метаданные, не исправляя их.
func validateSchema(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, `SELECT p.id,p.name,h.id,h.project_id,h.alias,h.base_url,s.id,s.username,s.current_host_id,r.host_id,r.area,r.path,r.kind,r.summary,r.updated_at,r.last_seen_at,k.id,k.project_id,k.area,k.path,k.title,k.body,k.sources,k.updated_at
     FROM projects p,hosts h,settings s,resource_index r,knowledge k LIMIT 0`)
	if err != nil {
		return fmt.Errorf("unsupported database schema: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("inspect database schema: %w", err)
	}
	var supported bool
	err = conn.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT GLOB 'sqlite_*')=5
 AND (SELECT count(*) FROM pragma_table_info('resource_index'))=7
 AND (SELECT count(*) FROM pragma_table_info('resource_index') WHERE name IN ('host_id','area','path','kind','updated_at') AND "notnull"=1)=5
 AND (SELECT group_concat(name,',') FROM (SELECT name FROM pragma_table_info('resource_index') WHERE pk>0 ORDER BY pk))='host_id,area,path'
 AND EXISTS (SELECT 1 FROM pragma_foreign_key_list('resource_index') WHERE "from"='host_id' AND "table"='hosts' AND "to"='id')
 AND (SELECT count(*) FROM pragma_table_info('knowledge'))=8
 AND EXISTS (SELECT 1 FROM pragma_table_info('knowledge') WHERE name='id' AND type='INTEGER' AND pk=1)
 AND (SELECT count(*) FROM pragma_table_info('knowledge') WHERE name IN ('project_id','title','body','sources','updated_at') AND "notnull"=1)=5
 AND (SELECT count(*) FROM pragma_table_info('knowledge') WHERE name IN ('area','path') AND "notnull"=0)=2
 AND EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name='knowledge' AND instr(upper(sql),'AUTOINCREMENT')>0)
 AND EXISTS (SELECT 1 FROM pragma_foreign_key_list('knowledge') WHERE "from"='project_id' AND "table"='projects' AND "to"='id')
 AND EXISTS (SELECT 1 FROM pragma_index_list('knowledge') i WHERE i."unique"=0 AND i.partial=0 AND (SELECT group_concat(name,',') FROM pragma_index_info(i.name))='project_id')
 AND (SELECT count(*) FROM pragma_table_info('projects'))=2
 AND EXISTS (SELECT 1 FROM pragma_table_info('projects') WHERE name='id' AND type='INTEGER' AND pk=1)
 AND EXISTS (SELECT 1 FROM pragma_table_info('hosts') WHERE name='id' AND type='INTEGER' AND pk=1)
 AND EXISTS (SELECT 1 FROM pragma_table_info('settings') WHERE name='id' AND type='INTEGER' AND pk=1)
 AND (SELECT count(*) FROM pragma_table_info('hosts'))=4
 AND (SELECT count(*) FROM pragma_table_info('settings'))=3
 AND (SELECT count(*) FROM pragma_table_info('hosts') WHERE name IN ('project_id','alias','base_url') AND "notnull"=1)=3
 AND EXISTS (SELECT 1 FROM pragma_table_info('projects') WHERE name='name' AND "notnull"=1)
 AND EXISTS (SELECT 1 FROM pragma_foreign_key_list('hosts') WHERE "from"='project_id' AND "table"='projects' AND "to"='id')
 AND EXISTS (SELECT 1 FROM pragma_foreign_key_list('settings') WHERE "from"='current_host_id' AND "table"='hosts' AND "to"='id')
 AND EXISTS (SELECT 1 FROM pragma_index_list('hosts') i WHERE i."unique"=1 AND (SELECT group_concat(name,',') FROM pragma_index_info(i.name))='alias')
 AND EXISTS (SELECT 1 FROM pragma_index_list('projects') i WHERE i."unique"=1 AND (SELECT group_concat(name,',') FROM pragma_index_info(i.name))='name')`).Scan(&supported)
	if err != nil {
		return fmt.Errorf("inspect database schema: %w", err)
	}
	if !supported {
		return fmt.Errorf("unsupported database schema: expected strict projects/hosts/settings/resource_index/knowledge schema version %d", schemaVersion)
	}
	return nil
}
