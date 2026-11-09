package localdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

var (
	ErrInvalidArgument = errors.New("invalid argument")
	ErrHostExists      = errors.New("host alias already exists")
	ErrHostNotFound    = errors.New("host not found")
)

type Host struct {
	ID          int64  `json:"id"`
	Alias       string `json:"alias"`
	BaseURL     string `json:"baseUrl"`
	Current     bool   `json:"current"`
	ProjectID   int64  `json:"projectId"`
	ProjectName string `json:"projectName"`
}

const hostFields = `id, alias, base_url,
    EXISTS (SELECT 1 FROM settings WHERE id = 1 AND current_host_id = hosts.id),
    project_id, (SELECT name FROM projects WHERE projects.id = hosts.project_id)`

// AddHost регистрирует адрес без обращения к серверу и изменения настроек.
func AddHost(ctx context.Context, db *sql.DB, alias, baseURL string, projectID int64) (Host, error) {
	if err := validateAlias(alias); err != nil {
		return Host{}, err
	}
	if err := validateBaseURL(baseURL); err != nil {
		return Host{}, err
	}
	if err := validateProjectID(projectID); err != nil {
		return Host{}, err
	}
	var host Host
	// INSERT атомарно выбирает существующий проект и не может создать привязку NULL.
	err := db.QueryRowContext(ctx,
		"INSERT INTO hosts (alias, base_url, project_id) SELECT ?, ?, id FROM projects WHERE id = ? RETURNING "+hostFields,
		alias, baseURL, projectID).Scan(&host.ID, &host.Alias, &host.BaseURL, &host.Current, &host.ProjectID, &host.ProjectName)
	if errors.Is(err, sql.ErrNoRows) {
		return Host{}, fmt.Errorf("%w: %d", ErrProjectNotFound, projectID)
	}
	if isUniqueConstraint(err) {
		return Host{}, fmt.Errorf("%w: %q", ErrHostExists, alias)
	}
	if err != nil {
		return Host{}, fmt.Errorf("add host: %w", err)
	}
	return host, nil
}

func ListHosts(ctx context.Context, db *sql.DB) ([]Host, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+hostFields+" FROM hosts ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("list hosts: %w", err)
	}
	defer rows.Close()
	hosts := make([]Host, 0)
	for rows.Next() {
		var host Host
		if err := rows.Scan(&host.ID, &host.Alias, &host.BaseURL, &host.Current, &host.ProjectID, &host.ProjectName); err != nil {
			return nil, fmt.Errorf("read host: %w", err)
		}
		hosts = append(hosts, host)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list hosts: %w", err)
	}
	return hosts, nil
}

// RenameHost меняет только alias, сохраняя ID, URL и ссылки в настройках.
func RenameHost(ctx context.Context, db *sql.DB, alias, newAlias string) (Host, error) {
	if err := validateAlias(alias); err != nil {
		return Host{}, err
	}
	if err := validateAlias(newAlias); err != nil {
		return Host{}, fmt.Errorf("newAlias: %w", err)
	}
	var host Host
	err := db.QueryRowContext(ctx,
		"UPDATE hosts SET alias = ? WHERE alias = ? RETURNING "+hostFields,
		newAlias, alias).Scan(&host.ID, &host.Alias, &host.BaseURL, &host.Current, &host.ProjectID, &host.ProjectName)
	if errors.Is(err, sql.ErrNoRows) {
		return Host{}, fmt.Errorf("%w: %q", ErrHostNotFound, alias)
	}
	if isUniqueConstraint(err) {
		return Host{}, fmt.Errorf("%w: %q", ErrHostExists, newAlias)
	}
	if err != nil {
		return Host{}, fmt.Errorf("rename host: %w", err)
	}
	return host, nil
}

// UpdateHostURL меняет только адрес, сохраняя идентичность регистрации и локальные данные.
func UpdateHostURL(ctx context.Context, db *sql.DB, alias, baseURL string) (HostContext, error) {
	if err := validateAlias(alias); err != nil {
		return HostContext{}, err
	}
	if err := validateBaseURL(baseURL); err != nil {
		return HostContext{}, err
	}
	var host HostContext
	err := db.QueryRowContext(ctx, `UPDATE hosts SET base_url = ? WHERE alias = ?
        RETURNING id, alias, base_url, project_id,
        (SELECT name FROM projects WHERE projects.id = hosts.project_id)`,
		baseURL, alias).Scan(&host.ID, &host.Alias, &host.BaseURL, &host.ProjectID, &host.ProjectName)
	if errors.Is(err, sql.ErrNoRows) {
		return HostContext{}, fmt.Errorf("%w: %q", ErrHostNotFound, alias)
	}
	if err != nil {
		return HostContext{}, fmt.Errorf("update host URL: %w", err)
	}
	return host, nil
}

func validateAlias(alias string) error {
	if strings.TrimSpace(alias) == "" {
		return fmt.Errorf("%w: alias must not be empty or whitespace", ErrInvalidArgument)
	}
	return nil
}

func validateBaseURL(raw string) error {
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Opaque != "" ||
		(!strings.EqualFold(endpoint.Scheme, "http") && !strings.EqualFold(endpoint.Scheme, "https")) ||
		endpoint.Hostname() == "" || endpoint.User != nil ||
		endpoint.RawQuery != "" || endpoint.ForceQuery || strings.Contains(raw, "#") {
		return fmt.Errorf("%w: baseUrl must be an absolute HTTP(S) URL without query, fragment or credentials", ErrInvalidArgument)
	}
	if port := endpoint.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return fmt.Errorf("%w: baseUrl has an invalid port", ErrInvalidArgument)
		}
	}
	path := strings.TrimSuffix(endpoint.Path, "/")
	if !strings.HasSuffix(path, "/__admin/zeta/api") && !strings.HasSuffix(path, "/__zeta/api") {
		return fmt.Errorf("%w: baseUrl must end with /__admin/zeta/api or /__zeta/api (optional trailing slash)", ErrInvalidArgument)
	}
	return nil
}
