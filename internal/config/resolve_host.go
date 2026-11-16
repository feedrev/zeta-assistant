package config

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

var ErrNoCurrentHost = errors.New("no current host selected")

// ResolveHost возвращает независимый снимок; Load освобождает блокировку
// до возврата контекста вызывающему HTTP-коду.
func (s *Store) ResolveHost(ctx context.Context, alias *string) (HostContext, error) {
	if alias != nil {
		if err := validateAlias(*alias); err != nil {
			return HostContext{}, err
		}
	}
	c, err := s.Load(ctx)
	if err != nil {
		return HostContext{}, fmt.Errorf("resolve host: %w", err)
	}
	var index int
	if alias != nil {
		index, err = requireHost(&c, *alias)
		if err != nil {
			return HostContext{}, err
		}
	} else {
		if c.Settings.CurrentHostID == nil {
			return HostContext{}, ErrNoCurrentHost
		}
		id := *c.Settings.CurrentHostID
		index = slices.IndexFunc(c.Hosts, func(h Host) bool { return h.ID == id })
		if index < 0 {
			return HostContext{}, fmt.Errorf("%w: currentHostId refers to missing host %d", ErrInvalidConfig, id)
		}
	}
	host := c.Hosts[index]
	project, err := requireHostProject(&c, host.ProjectID)
	if err != nil {
		return HostContext{}, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	return HostContext{ID: host.ID, Alias: host.Alias, BaseURL: host.BaseURL, ProjectID: host.ProjectID, ProjectName: project.Name}, nil
}
