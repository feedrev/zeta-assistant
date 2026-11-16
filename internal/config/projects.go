package config

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalidArgument = errors.New("invalid argument")
	ErrProjectNotFound = errors.New("project not found")
	ErrProjectExists   = errors.New("project name already exists")
)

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

func (s *Store) ListProjects(ctx context.Context) (ProjectListing, error) {
	c, err := s.Load(ctx)
	if err != nil {
		return ProjectListing{}, fmt.Errorf("list projects: %w", err)
	}
	slices.SortFunc(c.Projects, func(a, b Project) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(c.Hosts, func(a, b Host) int { return cmp.Compare(a.ID, b.ID) })
	hosts := make(map[int64][]ProjectHost)
	for _, host := range c.Hosts {
		current := c.Settings.CurrentHostID != nil && *c.Settings.CurrentHostID == host.ID
		hosts[host.ProjectID] = append(hosts[host.ProjectID], ProjectHost{ID: host.ID, Alias: host.Alias, BaseURL: host.BaseURL, Current: current})
	}
	listing := ProjectListing{Projects: make([]ProjectHosts, 0, len(c.Projects))}
	for _, project := range c.Projects {
		group := hosts[project.ID]
		if group == nil {
			group = []ProjectHost{}
		}
		listing.Projects = append(listing.Projects, ProjectHosts{ID: project.ID, Name: project.Name, Hosts: group})
	}
	return listing, nil
}

func (s *Store) CreateProject(ctx context.Context, name string) (Project, error) {
	if err := validateProjectName(name); err != nil {
		return Project{}, err
	}
	var project Project
	_, err := s.Update(ctx, func(c *Config) error {
		for _, existing := range c.Projects {
			if existing.Name == name {
				return fmt.Errorf("%w: %q", ErrProjectExists, name)
			}
		}
		id, err := allocateProjectID(c.Projects, rand.Reader)
		if err != nil {
			return err
		}
		project = Project{ID: id, Name: name}
		c.Projects = append(c.Projects, project)
		return nil
	})
	if err != nil {
		return Project{}, err
	}
	return project, nil
}

func (s *Store) RenameProject(ctx context.Context, projectID int64, newName string) (Project, error) {
	if err := validateProjectID(projectID); err != nil {
		return Project{}, err
	}
	if err := validateProjectName(newName); err != nil {
		return Project{}, err
	}
	var project Project
	_, err := s.Update(ctx, func(c *Config) error {
		index := slices.IndexFunc(c.Projects, func(p Project) bool { return p.ID == projectID })
		if index < 0 {
			return fmt.Errorf("%w: %d", ErrProjectNotFound, projectID)
		}
		for _, existing := range c.Projects {
			if existing.ID != projectID && existing.Name == newName {
				return fmt.Errorf("%w: %q", ErrProjectExists, newName)
			}
		}
		c.Projects[index].Name = newName
		project = c.Projects[index]
		return nil
	})
	if err != nil {
		return Project{}, err
	}
	return project, nil
}

func allocateProjectID(projects []Project, random io.Reader) (int64, error) {
	ids := make([]int64, len(projects))
	for i, project := range projects {
		ids[i] = project.ID
	}
	id, err := allocateRowID(ids, random)
	if err != nil {
		return 0, fmt.Errorf("allocate project ID: %w", err)
	}
	return id, nil
}
