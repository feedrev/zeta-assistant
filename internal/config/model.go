package config

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

const currentVersion = 1

var (
	ErrInvalidConfig      = errors.New("invalid configuration")
	ErrUnsupportedVersion = errors.New("unsupported configuration version")
	ErrCommitUncertain    = errors.New("configuration replaced, durability not confirmed")
)

type Config struct {
	Version  int       `json:"version"`
	Projects []Project `json:"projects"`
	Hosts    []Host    `json:"hosts"`
	Settings Settings  `json:"settings"`
}

type Project struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type Host struct {
	ID        int64  `json:"id"`
	Alias     string `json:"alias"`
	BaseURL   string `json:"baseUrl"`
	ProjectID int64  `json:"projectId"`
}

type Settings struct {
	Username      *string `json:"username"`
	CurrentHostID *int64  `json:"currentHostId"`
}

func emptyConfig() Config {
	return Config{Version: currentVersion, Projects: []Project{}, Hosts: []Host{}}
}

func validateVersion(version int) error {
	if version != currentVersion {
		return fmt.Errorf("%w: %d (supported: %d)", ErrUnsupportedVersion, version, currentVersion)
	}
	return nil
}

func validate(c Config) error {
	if err := validateVersion(c.Version); err != nil {
		return err
	}
	if c.Projects == nil || c.Hosts == nil {
		return fmt.Errorf("%w: projects and hosts must be arrays", ErrInvalidConfig)
	}
	projects := make(map[int64]bool, len(c.Projects))
	names := make(map[string]bool, len(c.Projects))
	for _, p := range c.Projects {
		if p.ID <= 0 || projects[p.ID] {
			return fmt.Errorf("%w: invalid or duplicate project ID %d", ErrInvalidConfig, p.ID)
		}
		if err := validateProjectName(p.Name); err != nil {
			return fmt.Errorf("%w: project %d: %v", ErrInvalidConfig, p.ID, err)
		}
		if names[p.Name] {
			return fmt.Errorf("%w: duplicate project name", ErrInvalidConfig)
		}
		projects[p.ID], names[p.Name] = true, true
	}
	hosts := make(map[int64]bool, len(c.Hosts))
	aliases := make(map[string]bool, len(c.Hosts))
	for _, h := range c.Hosts {
		if h.ID <= 0 || hosts[h.ID] {
			return fmt.Errorf("%w: invalid or duplicate host ID %d", ErrInvalidConfig, h.ID)
		}
		if !projects[h.ProjectID] {
			return fmt.Errorf("%w: host %d refers to missing project %d", ErrInvalidConfig, h.ID, h.ProjectID)
		}
		if !utf8.ValidString(h.Alias) {
			return fmt.Errorf("%w: host alias is not UTF-8", ErrInvalidConfig)
		}
		if err := validateAlias(h.Alias); err != nil {
			return fmt.Errorf("%w: host %d: %v", ErrInvalidConfig, h.ID, err)
		}
		if aliases[h.Alias] {
			return fmt.Errorf("%w: duplicate host alias", ErrInvalidConfig)
		}
		if !utf8.ValidString(h.BaseURL) {
			return fmt.Errorf("%w: baseUrl is not UTF-8", ErrInvalidConfig)
		}
		if err := validateBaseURL(h.BaseURL); err != nil {
			return fmt.Errorf("%w: host %d: %v", ErrInvalidConfig, h.ID, err)
		}
		hosts[h.ID], aliases[h.Alias] = true, true
	}
	if id := c.Settings.CurrentHostID; id != nil && !hosts[*id] {
		return fmt.Errorf("%w: currentHostId refers to missing host %d", ErrInvalidConfig, *id)
	}
	if name := c.Settings.Username; name != nil {
		if !utf8.ValidString(*name) {
			return fmt.Errorf("%w: username is not UTF-8", ErrInvalidConfig)
		}
		if err := validateUsername(*name); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidConfig, err)
		}
	}
	return nil
}
