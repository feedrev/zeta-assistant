package config

import (
	"context"
	"slices"
)

type HostRemoval struct {
	RemovedHosts       int64 `json:"removedHosts"`
	CurrentHostCleared bool  `json:"currentHostCleared"`
}

func (s *Store) RemoveHost(ctx context.Context, alias string) (HostRemoval, error) {
	if err := validateAlias(alias); err != nil {
		return HostRemoval{}, err
	}
	var result HostRemoval
	_, err := s.Update(ctx, func(c *Config) error {
		index, err := requireHost(c, alias)
		if err != nil {
			return err
		}
		current := c.Settings.CurrentHostID != nil && *c.Settings.CurrentHostID == c.Hosts[index].ID
		if current {
			c.Settings.CurrentHostID = nil
		}
		c.Hosts = slices.Delete(c.Hosts, index, index+1)
		result = HostRemoval{RemovedHosts: 1, CurrentHostCleared: current}
		return nil
	})
	if err != nil {
		return HostRemoval{}, err
	}
	return result, nil
}
