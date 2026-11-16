package config

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func removalStore(t *testing.T) (*Store, Project, Project, []HostInfo) {
	t.Helper()
	s, p, q := hostStore(t)
	var hosts []HostInfo
	for i, alias := range []string{"selected", "second", "foreign"} {
		project := p.ID
		if i == 2 {
			project = q.ID
		}
		host, err := s.AddHost(context.Background(), alias, "https://example.test/__zeta/api", project)
		if err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, host)
	}
	if _, err := s.Update(context.Background(), func(c *Config) error {
		c.Settings = Settings{Username: new("tester"), CurrentHostID: &hosts[0].ID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return s, p, q, hosts
}

func TestRemoveHostLifecycleAndReopen(t *testing.T) {
	s, p, q, hosts := removalStore(t)
	ctx := context.Background()
	before, err := s.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := s.RemoveHost(ctx, "second")
	if err != nil || removed != (HostRemoval{RemovedHosts: 1}) {
		t.Fatalf("non-current removal=%+v %v", removed, err)
	}
	after, err := s.Load(ctx)
	if err != nil || !reflect.DeepEqual(after.Projects, before.Projects) || !reflect.DeepEqual(after.Settings, before.Settings) || !reflect.DeepEqual(after.Hosts, []Host{before.Hosts[0], before.Hosts[2]}) {
		t.Fatalf("non-current removal changed other data: %+v %v", after, err)
	}
	removed, err = s.RemoveHost(ctx, "selected")
	if err != nil || removed != (HostRemoval{RemovedHosts: 1, CurrentHostCleared: true}) {
		t.Fatalf("current removal=%+v %v", removed, err)
	}
	raw, err := json.Marshal(removed)
	if err != nil || string(raw) != `{"removedHosts":1,"currentHostCleared":true}` {
		t.Fatalf("removal contract=%s %v", raw, err)
	}
	reopened, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := reopened.Load(ctx)
	if err != nil || saved.Settings.CurrentHostID != nil || *saved.Settings.Username != "tester" || !reflect.DeepEqual(saved.Projects, before.Projects) || !reflect.DeepEqual(saved.Hosts, []Host{before.Hosts[2]}) {
		t.Fatalf("reopened removal=%+v %v", saved, err)
	}
	groups, err := s.ListProjects(ctx)
	if err != nil || len(groups.Projects) != 2 || groups.Projects[0].ID != p.ID || groups.Projects[0].Hosts == nil || len(groups.Projects[0].Hosts) != 0 || groups.Projects[1].ID != q.ID || len(groups.Projects[1].Hosts) != 1 {
		t.Fatalf("last-host project lost: %+v %v", groups, err)
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := s.RemoveHost(ctx, "selected"); !errors.Is(err, ErrHostNotFound) || result != (HostRemoval{}) {
		t.Fatalf("repeated removal=%+v %v", result, err)
	}
	unchanged(t, s, data)
	removed, err = s.RemoveHost(ctx, "foreign")
	if err != nil || removed != (HostRemoval{RemovedHosts: 1}) {
		t.Fatalf("last host without current=%+v %v", removed, err)
	}
	saved, err = s.Load(ctx)
	if err != nil || saved.Hosts == nil || len(saved.Hosts) != 0 || len(saved.Projects) != 2 || saved.Settings.CurrentHostID != nil {
		t.Fatalf("empty configuration damaged: %+v %v", saved, err)
	}
	restored, err := s.AddHost(ctx, "restored", hosts[0].BaseURL, p.ID)
	if err != nil || restored.Current || restored.ProjectID != p.ID {
		t.Fatalf("preserved project unusable: %+v %v", restored, err)
	}
}

func TestRemoveHostExactAliasAndValidation(t *testing.T) {
	s, p, _ := hostStore(t)
	ctx := context.Background()
	var hosts []HostInfo
	for _, alias := range []string{"qa", "QA", " qa ", "é", "e\u0301", "with\x00NUL"} {
		h, err := s.AddHost(ctx, alias, "https://example.test/__zeta/api", p.ID)
		if err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, h)
	}
	if _, err := s.Update(ctx, func(c *Config) error { c.Settings.CurrentHostID = &hosts[0].ID; return nil }); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"missing", " qa", "Qa", "' OR 1=1 --"} {
		result, err := s.RemoveHost(ctx, alias)
		if !errors.Is(err, ErrHostNotFound) || result != (HostRemoval{}) {
			t.Fatalf("unknown alias %q: %+v %v", alias, result, err)
		}
	}
	for _, alias := range []string{"", " ", "\t\n", "\u2003"} {
		result, err := s.RemoveHost(ctx, alias)
		if !errors.Is(err, ErrInvalidArgument) || result != (HostRemoval{}) {
			t.Fatalf("invalid alias %q: %+v %v", alias, result, err)
		}
	}
	unchanged(t, s, before)
	for _, alias := range []string{" qa ", "QA", "with\x00NUL"} {
		result, err := s.RemoveHost(ctx, alias)
		if err != nil || result != (HostRemoval{RemovedHosts: 1}) {
			t.Fatalf("exact alias %q: %+v %v", alias, result, err)
		}
	}
	remaining, err := s.ListHosts(ctx)
	if err != nil || len(remaining) != 3 || remaining[0].Alias != "qa" || !remaining[0].Current || remaining[1].Alias != "é" || remaining[2].Alias != "e\u0301" {
		t.Fatalf("exact deletion affected other aliases: %+v %v", remaining, err)
	}
}

func TestRemoveHostLargeIDsAndReusedIdentity(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.Update(ctx, func(c *Config) error {
		c.Projects = []Project{{ID: 9007199254740993, Name: "Large"}}
		c.Hosts = []Host{{ID: math.MaxInt64, Alias: "large", BaseURL: "https://example.test/__zeta/api", ProjectID: c.Projects[0].ID}}
		c.Settings = Settings{Username: new("user"), CurrentHostID: new(int64(math.MaxInt64))}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	removed, err := s.RemoveHost(ctx, "large")
	if err != nil || removed != (HostRemoval{RemovedHosts: 1, CurrentHostCleared: true}) {
		t.Fatalf("large ID removal=%+v %v", removed, err)
	}
	saved, err := s.Load(ctx)
	if err != nil || saved.Settings.CurrentHostID != nil || len(saved.Projects) != 1 || saved.Projects[0].ID != 9007199254740993 || len(saved.Hosts) != 0 {
		t.Fatalf("large project/selection damaged: %+v %v", saved, err)
	}
	h, err := s.AddHost(ctx, "again", "https://example.test/__zeta/api", saved.Projects[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, func(c *Config) error { c.Settings.CurrentHostID = &h.ID; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RemoveHost(ctx, "again"); err != nil {
		t.Fatal(err)
	}
	replacement, err := s.AddHost(ctx, "again", h.BaseURL, h.ProjectID)
	if err != nil || replacement.ID != h.ID || replacement.Current {
		t.Fatalf("reused ID inherited current selection: %+v %v", replacement, err)
	}
}

func TestRemoveHostErrorsPreserveConfiguration(t *testing.T) {
	s, _, _, _ := removalStore(t)
	ctx := context.Background()
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	result, err := s.RemoveHost(cancelled, "selected")
	if !errors.Is(err, context.Canceled) || result != (HostRemoval{}) {
		t.Fatalf("cancellation=%+v %v", result, err)
	}
	unchanged(t, s, before)
	if runtime.GOOS != "windows" {
		t.Run("write failure", func(t *testing.T) {
			dir := filepath.Dir(s.path)
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(dir, 0o700)
			probe, err := os.CreateTemp(dir, "probe-")
			if err == nil {
				probe.Close()
				os.Remove(probe.Name())
				t.Skip("user bypasses Unix permissions")
			}
			result, err := s.RemoveHost(ctx, "selected")
			if err == nil || result != (HostRemoval{}) {
				t.Fatalf("write error hidden: %+v %v", result, err)
			}
			unchanged(t, s, before)
		})
	}
	broken := []byte(`{"version":1`)
	if err := os.WriteFile(s.path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if result, err := s.RemoveHost(ctx, "selected"); !errors.Is(err, ErrInvalidConfig) || result != (HostRemoval{}) {
		t.Fatalf("corrupt config=%+v %v", result, err)
	}
	unchanged(t, s, broken)
}
