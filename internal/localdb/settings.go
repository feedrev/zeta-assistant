package localdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var ErrNoCurrentHost = errors.New("no current host selected")

// HostContext — снимок значений для операции, независимый от последующих изменений настроек.
type HostContext struct {
	ID          int64  `json:"id"`
	Alias       string `json:"alias"`
	BaseURL     string `json:"baseUrl"`
	ProjectID   int64  `json:"projectId"`
	ProjectName string `json:"projectName"`
}

type Settings struct {
	Username    *string      `json:"username"`
	CurrentHost *HostContext `json:"currentHost"`
}

// SettingsUpdate отличает отсутствующее поле от явно очищенного значением nil.
type SettingsUpdate struct {
	UsernameSet    bool
	Username       *string
	CurrentHostSet bool
	CurrentHost    *string
}

const settingsQuery = `SELECT s.username, h.id, h.alias, h.base_url, h.project_id, p.name
    FROM settings s LEFT JOIN (hosts h JOIN projects p ON p.id = h.project_id) ON h.id = s.current_host_id
    WHERE s.id = 1`

func GetSettings(ctx context.Context, db *sql.DB) (Settings, error) {
	return readSettings(db.QueryRowContext(ctx, settingsQuery))
}

func UpdateSettings(ctx context.Context, db *sql.DB, update SettingsUpdate) (Settings, error) {
	if update.UsernameSet && update.Username != nil {
		username := *update.Username
		if strings.TrimSpace(username) == "" || username == "." || username == ".." ||
			strings.ContainsAny(username, "/\\\x00") {
			return Settings{}, fmt.Errorf("%w: username must be one non-empty directory name, not . or .., without separators or NUL", ErrInvalidArgument)
		}
	}
	if update.CurrentHostSet && update.CurrentHost != nil {
		if err := validateAlias(*update.CurrentHost); err != nil {
			return Settings{}, fmt.Errorf("currentHost: %w", err)
		}
	}
	if !update.UsernameSet && !update.CurrentHostSet {
		return GetSettings(ctx, db)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Settings{}, fmt.Errorf("begin settings update: %w", err)
	}
	defer tx.Rollback()

	var currentHostID *int64
	if update.CurrentHostSet && update.CurrentHost != nil {
		var id int64
		err := tx.QueryRowContext(ctx, "SELECT id FROM hosts WHERE alias = ?", *update.CurrentHost).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return Settings{}, fmt.Errorf("%w: %q", ErrHostNotFound, *update.CurrentHost)
		}
		if err != nil {
			return Settings{}, fmt.Errorf("find currentHost: %w", err)
		}
		currentHostID = &id
	}
	_, err = tx.ExecContext(ctx, `UPDATE settings
        SET username = CASE WHEN ? THEN ? ELSE username END,
            current_host_id = CASE WHEN ? THEN ? ELSE current_host_id END
        WHERE id = 1`,
		update.UsernameSet, update.Username, update.CurrentHostSet, currentHostID)
	if err != nil {
		return Settings{}, fmt.Errorf("update settings: %w", err)
	}
	settings, err := readSettings(tx.QueryRowContext(ctx, settingsQuery))
	if err != nil {
		return Settings{}, err
	}
	if err := tx.Commit(); err != nil {
		return Settings{}, fmt.Errorf("commit settings update: %w", err)
	}
	return settings, nil
}

func readSettings(row *sql.Row) (Settings, error) {
	var username, alias, baseURL sql.NullString
	var hostID sql.NullInt64
	var projectID sql.NullInt64
	var projectName sql.NullString
	if err := row.Scan(&username, &hostID, &alias, &baseURL, &projectID, &projectName); err != nil {
		return Settings{}, fmt.Errorf("read settings: %w", err)
	}
	var settings Settings
	if username.Valid {
		settings.Username = &username.String
	}
	if hostID.Valid {
		settings.CurrentHost = &HostContext{ID: hostID.Int64, Alias: alias.String, BaseURL: baseURL.String, ProjectID: projectID.Int64, ProjectName: projectName.String}
	}
	return settings, nil
}

// ResolveHost одним запросом читает явный alias или глобальный выбор при nil.
// Вызывающий код сохраняет полученный снимок на всё время операции.
func ResolveHost(ctx context.Context, db *sql.DB, alias *string) (HostContext, error) {
	var row *sql.Row
	if alias != nil {
		if err := validateAlias(*alias); err != nil {
			return HostContext{}, err
		}
		row = db.QueryRowContext(ctx, "SELECT h.id, h.alias, h.base_url, h.project_id, p.name FROM hosts h JOIN projects p ON p.id = h.project_id WHERE h.alias = ?", *alias)
	} else {
		row = db.QueryRowContext(ctx, `SELECT h.id, h.alias, h.base_url, h.project_id, p.name
            FROM settings s JOIN hosts h ON h.id = s.current_host_id
            JOIN projects p ON p.id = h.project_id WHERE s.id = 1`)
	}
	var host HostContext
	err := row.Scan(&host.ID, &host.Alias, &host.BaseURL, &host.ProjectID, &host.ProjectName)
	if errors.Is(err, sql.ErrNoRows) {
		if alias == nil {
			return HostContext{}, ErrNoCurrentHost
		}
		return HostContext{}, fmt.Errorf("%w: %q", ErrHostNotFound, *alias)
	}
	if err != nil {
		return HostContext{}, fmt.Errorf("resolve host: %w", err)
	}
	return host, nil
}
