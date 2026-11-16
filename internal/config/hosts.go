package config

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

var (
	ErrHostExists   = errors.New("host alias already exists")
	ErrHostNotFound = errors.New("host not found")
)

// HostInfo — результат операции; вычисляемые поля не входят в Config.Hosts.
type HostInfo struct {
	ID          int64  `json:"id"`
	Alias       string `json:"alias"`
	BaseURL     string `json:"baseUrl"`
	Current     bool   `json:"current"`
	ProjectID   int64  `json:"projectId"`
	ProjectName string `json:"projectName"`
}

type HostContext struct {
	ID          int64  `json:"id"`
	Alias       string `json:"alias"`
	BaseURL     string `json:"baseUrl"`
	ProjectID   int64  `json:"projectId"`
	ProjectName string `json:"projectName"`
}

func (s *Store) ListHosts(ctx context.Context) ([]HostInfo, error) {
	c, err := s.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("list hosts: %w", err)
	}
	slices.SortFunc(c.Hosts, func(a, b Host) int { return cmp.Compare(a.ID, b.ID) })
	result := make([]HostInfo, 0, len(c.Hosts))
	for _, host := range c.Hosts {
		project, err := requireHostProject(&c, host.ProjectID)
		if err != nil {
			return nil, err
		}
		result = append(result, hostInfo(host, project, c.Settings.CurrentHostID))
	}
	return result, nil
}

func (s *Store) AddHost(ctx context.Context, alias, baseURL string, projectID int64) (HostInfo, error) {
	if err := validateAlias(alias); err != nil {
		return HostInfo{}, err
	}
	if err := validateBaseURL(baseURL); err != nil {
		return HostInfo{}, err
	}
	if err := validateProjectID(projectID); err != nil {
		return HostInfo{}, err
	}
	var result HostInfo
	_, err := s.Update(ctx, func(c *Config) error {
		project, err := requireHostProject(c, projectID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(c.Hosts, func(h Host) bool { return h.Alias == alias }) {
			return fmt.Errorf("%w: %q", ErrHostExists, alias)
		}
		id, err := allocateHostID(c.Hosts, rand.Reader)
		if err != nil {
			return err
		}
		host := Host{ID: id, Alias: alias, BaseURL: baseURL, ProjectID: projectID}
		c.Hosts = append(c.Hosts, host)
		result = hostInfo(host, project, c.Settings.CurrentHostID)
		return nil
	})
	if err != nil {
		return HostInfo{}, err
	}
	return result, nil
}

func (s *Store) RenameHost(ctx context.Context, alias, newAlias string) (HostInfo, error) {
	if err := validateAlias(alias); err != nil {
		return HostInfo{}, err
	}
	if err := validateAlias(newAlias); err != nil {
		return HostInfo{}, fmt.Errorf("newAlias: %w", err)
	}
	var result HostInfo
	_, err := s.Update(ctx, func(c *Config) error {
		index, err := requireHost(c, alias)
		if err != nil {
			return err
		}
		for _, host := range c.Hosts {
			if host.ID != c.Hosts[index].ID && host.Alias == newAlias {
				return fmt.Errorf("%w: %q", ErrHostExists, newAlias)
			}
		}
		project, err := requireHostProject(c, c.Hosts[index].ProjectID)
		if err != nil {
			return err
		}
		c.Hosts[index].Alias = newAlias
		result = hostInfo(c.Hosts[index], project, c.Settings.CurrentHostID)
		return nil
	})
	if err != nil {
		return HostInfo{}, err
	}
	return result, nil
}

func (s *Store) SetHostProject(ctx context.Context, alias string, projectID int64) (HostInfo, error) {
	if err := validateAlias(alias); err != nil {
		return HostInfo{}, err
	}
	if err := validateProjectID(projectID); err != nil {
		return HostInfo{}, err
	}
	var result HostInfo
	_, err := s.Update(ctx, func(c *Config) error {
		project, err := requireHostProject(c, projectID)
		if err != nil {
			return err
		}
		index, err := requireHost(c, alias)
		if err != nil {
			return err
		}
		c.Hosts[index].ProjectID = projectID
		result = hostInfo(c.Hosts[index], project, c.Settings.CurrentHostID)
		return nil
	})
	if err != nil {
		return HostInfo{}, err
	}
	return result, nil
}

func (s *Store) UpdateHostURL(ctx context.Context, alias, baseURL string) (HostContext, error) {
	if err := validateAlias(alias); err != nil {
		return HostContext{}, err
	}
	if err := validateBaseURL(baseURL); err != nil {
		return HostContext{}, err
	}
	var result HostContext
	_, err := s.Update(ctx, func(c *Config) error {
		index, err := requireHost(c, alias)
		if err != nil {
			return err
		}
		project, err := requireHostProject(c, c.Hosts[index].ProjectID)
		if err != nil {
			return err
		}
		c.Hosts[index].BaseURL = baseURL
		host := c.Hosts[index]
		result = HostContext{ID: host.ID, Alias: host.Alias, BaseURL: host.BaseURL, ProjectID: host.ProjectID, ProjectName: project.Name}
		return nil
	})
	if err != nil {
		return HostContext{}, err
	}
	return result, nil
}

func hostInfo(host Host, project Project, current *int64) HostInfo {
	return HostInfo{ID: host.ID, Alias: host.Alias, BaseURL: host.BaseURL, Current: current != nil && *current == host.ID, ProjectID: host.ProjectID, ProjectName: project.Name}
}

func requireHost(c *Config, alias string) (int, error) {
	index := slices.IndexFunc(c.Hosts, func(h Host) bool { return h.Alias == alias })
	if index < 0 {
		return -1, fmt.Errorf("%w: %q", ErrHostNotFound, alias)
	}
	return index, nil
}

func requireHostProject(c *Config, id int64) (Project, error) {
	for _, project := range c.Projects {
		if project.ID == id {
			return project, nil
		}
	}
	return Project{}, fmt.Errorf("%w: %d", ErrProjectNotFound, id)
}

func allocateHostID(hosts []Host, random io.Reader) (int64, error) {
	ids := make([]int64, len(hosts))
	for i, host := range hosts {
		ids[i] = host.ID
	}
	id, err := allocateRowID(ids, random)
	if err != nil {
		return 0, fmt.Errorf("allocate host ID: %w", err)
	}
	return id, nil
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
		endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || strings.Contains(raw, "#") {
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
