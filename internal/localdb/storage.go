// Package localdb открывает локальную БД SQLite.
package localdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Open создаёт каталог данных и инициализирует БД.
// Вызывающий код должен закрыть её.
func Open(ctx context.Context) (*sql.DB, error) {
	if err := registerSearchLower(); err != nil {
		return nil, fmt.Errorf("register SQLite search function: %w", err)
	}
	path, err := databasePath(runtime.GOOS)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}

	uriPath := filepath.ToSlash(path)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath // В Windows URI файла SQLite имеет вид /C:/...
	}
	dsn := url.URL{
		Scheme: "file",
		Path:   uriPath,
		RawQuery: url.Values{
			"_pragma": {"foreign_keys(1)", "busy_timeout(5000)"},
		}.Encode(),
	}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := initialize(ctx, db); err != nil {
		return nil, errors.Join(fmt.Errorf("initialize database: %w", err), db.Close())
	}
	return db, nil
}

func databasePath(goos string) (string, error) {
	if dir := os.Getenv("ZCODE_PLUGIN_DATA"); dir != "" {
		return filepath.Abs(filepath.Join(dir, "state.sqlite3"))
	}

	var dir string
	switch goos {
	case "windows":
		dir = os.Getenv("LOCALAPPDATA")
		if dir == "" {
			return "", fmt.Errorf("resolve database path: LOCALAPPDATA is empty")
		}
		dir = filepath.Join(dir, "ZetaAssistant")
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve database path: %w", err)
		}
		dir = filepath.Join(home, "Library", "Application Support", "ZetaAssistant")
	default:
		dir = os.Getenv("XDG_DATA_HOME")
		if dir == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("resolve database path: %w", err)
			}
			dir = filepath.Join(home, ".local", "share")
		}
		dir = filepath.Join(dir, "zeta-assistant")
	}
	return filepath.Abs(filepath.Join(dir, "state.sqlite3"))
}

func isUniqueConstraint(err error) bool {
	var sqliteErr *sqlite.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}
