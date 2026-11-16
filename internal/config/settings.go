package config

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// SettingsInfo — снимок настроек для ответа; контекст хоста не хранится в JSON.
type SettingsInfo struct {
	Username    *string      `json:"username"`
	CurrentHost *HostContext `json:"currentHost"`
}

// Флаги наличия отличают пропущенное поле от явно переданного null.
type SettingsUpdate struct {
	UsernameSet    bool
	Username       *string
	CurrentHostSet bool
	CurrentHost    *string
}

func (s *Store) GetSettings(ctx context.Context) (SettingsInfo, error) {
	c, err := s.Load(ctx)
	if err != nil {
		return SettingsInfo{}, err
	}
	return settingsInfo(c)
}

func (s *Store) UpdateSettings(ctx context.Context, update SettingsUpdate) (SettingsInfo, error) {
	if update.UsernameSet && update.Username != nil {
		if err := validateUsername(*update.Username); err != nil {
			return SettingsInfo{}, err
		}
	}
	if update.CurrentHostSet && update.CurrentHost != nil {
		if err := validateAlias(*update.CurrentHost); err != nil {
			return SettingsInfo{}, fmt.Errorf("currentHost: %w", err)
		}
	}
	if !update.UsernameSet && !update.CurrentHostSet {
		return s.GetSettings(ctx)
	}
	var result SettingsInfo
	_, err := s.Update(ctx, func(c *Config) error {
		var currentHostID *int64
		if update.CurrentHostSet && update.CurrentHost != nil {
			index, err := requireHost(c, *update.CurrentHost)
			if err != nil {
				return err
			}
			id := c.Hosts[index].ID
			currentHostID = &id
		}
		if update.UsernameSet {
			c.Settings.Username = nil
			if update.Username != nil {
				username := *update.Username
				c.Settings.Username = &username
			}
		}
		if update.CurrentHostSet {
			c.Settings.CurrentHostID = currentHostID
		}
		var err error
		result, err = settingsInfo(*c)
		return err
	})
	if err != nil {
		return SettingsInfo{}, err
	}
	return result, nil
}

func settingsInfo(c Config) (SettingsInfo, error) {
	var result SettingsInfo
	if c.Settings.Username != nil {
		username := *c.Settings.Username
		result.Username = &username
	}
	if c.Settings.CurrentHostID == nil {
		return result, nil
	}
	id := *c.Settings.CurrentHostID
	index := slices.IndexFunc(c.Hosts, func(h Host) bool { return h.ID == id })
	if index < 0 {
		return SettingsInfo{}, fmt.Errorf("%w: currentHostId refers to missing host %d", ErrInvalidConfig, id)
	}
	host := c.Hosts[index]
	project, err := requireHostProject(&c, host.ProjectID)
	if err != nil {
		return SettingsInfo{}, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	result.CurrentHost = &HostContext{ID: host.ID, Alias: host.Alias, BaseURL: host.BaseURL, ProjectID: host.ProjectID, ProjectName: project.Name}
	return result, nil
}

func validateUsername(username string) error {
	if strings.TrimSpace(username) == "" || username == "." || username == ".." || strings.ContainsAny(username, "/\\\x00") {
		return fmt.Errorf("%w: username must be one non-empty directory name, not . or .., without separators or NUL", ErrInvalidArgument)
	}
	return nil
}
