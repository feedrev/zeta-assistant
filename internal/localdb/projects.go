package localdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

var (
	ErrProjectNotFound = errors.New("project not found")
	ErrProjectExists   = errors.New("project name already exists")
)

// Project — стабильная локальная идентичность; имя не используется как ключ связи.
type Project struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type ProjectHost struct {
	ID      int64  `json:"id"`
	Alias   string `json:"alias"`
	BaseURL string `json:"baseUrl"`
	Current bool   `json:"current"`
}

type ProjectHosts struct {
	ID    int64         `json:"id"`
	Name  string        `json:"name"`
	Hosts []ProjectHost `json:"hosts"`
}

type ProjectListing struct {
	Projects []ProjectHosts `json:"projects"`
}

func validateProjectID(id int64) error {
	if id <= 0 {
		return fmt.Errorf("%w: projectId must be a positive integer", ErrInvalidArgument)
	}
	return nil
}

func validateProjectName(name string) error {
	if !utf8.ValidString(name) || strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 128 {
		return fmt.Errorf("%w: project name must contain non-whitespace and have 1 to 128 Unicode code points", ErrInvalidArgument)
	}
	return nil
}

func CreateProject(ctx context.Context, db *sql.DB, name string) (Project, error) {
	if err := validateProjectName(name); err != nil {
		return Project{}, err
	}
	var project Project
	err := db.QueryRowContext(ctx, "INSERT INTO projects (name) VALUES (?) RETURNING id, name", name).Scan(&project.ID, &project.Name)
	if isUniqueConstraint(err) {
		return Project{}, fmt.Errorf("%w: %q", ErrProjectExists, name)
	}
	if err != nil {
		return Project{}, fmt.Errorf("create project: %w", err)
	}
	return project, nil
}

func RenameProject(ctx context.Context, db *sql.DB, projectID int64, newName string) (Project, error) {
	if err := validateProjectID(projectID); err != nil {
		return Project{}, err
	}
	if err := validateProjectName(newName); err != nil {
		return Project{}, err
	}
	var project Project
	err := db.QueryRowContext(ctx, "UPDATE projects SET name = ? WHERE id = ? RETURNING id, name", newName, projectID).Scan(&project.ID, &project.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, fmt.Errorf("%w: %d", ErrProjectNotFound, projectID)
	}
	if isUniqueConstraint(err) {
		return Project{}, fmt.Errorf("%w: %q", ErrProjectExists, newName)
	}
	if err != nil {
		return Project{}, fmt.Errorf("rename project: %w", err)
	}
	return project, nil
}

// ListProjects читает единый снимок SQLite, включая проекты без хостов.
func ListProjects(ctx context.Context, db *sql.DB) (ProjectListing, error) {
	rows, err := db.QueryContext(ctx, `SELECT p.id,p.name,h.id,h.alias,h.base_url,
     EXISTS (SELECT 1 FROM settings WHERE id=1 AND current_host_id=h.id)
     FROM projects p LEFT JOIN hosts h ON h.project_id=p.id ORDER BY p.id,h.id`)
	if err != nil {
		return ProjectListing{}, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()
	result := ProjectListing{Projects: []ProjectHosts{}}
	for rows.Next() {
		var projectID int64
		var hostID sql.NullInt64
		var projectName string
		var alias, baseURL sql.NullString
		var current bool
		if err := rows.Scan(&projectID, &projectName, &hostID, &alias, &baseURL, &current); err != nil {
			return ProjectListing{}, fmt.Errorf("read project host: %w", err)
		}
		host := ProjectHost{ID: hostID.Int64, Alias: alias.String, BaseURL: baseURL.String, Current: current}
		if len(result.Projects) == 0 || result.Projects[len(result.Projects)-1].ID != projectID {
			result.Projects = append(result.Projects, ProjectHosts{ID: projectID, Name: projectName, Hosts: []ProjectHost{}})
		}
		if hostID.Valid {
			group := &result.Projects[len(result.Projects)-1]
			group.Hosts = append(group.Hosts, host)
		}
	}
	if err := rows.Err(); err != nil {
		return ProjectListing{}, fmt.Errorf("list projects: %w", err)
	}
	return result, nil
}
