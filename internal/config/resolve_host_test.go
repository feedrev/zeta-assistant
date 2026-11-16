package config

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestResolveHostExplicitCurrentAndNoFallback(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if host, err := s.ResolveHost(ctx, nil); !errors.Is(err, ErrNoCurrentHost) || host != (HostContext{}) {
		t.Fatalf("empty current=%+v %v", host, err)
	}
	p, err := s.CreateProject(ctx, "Project")
	if err != nil {
		t.Fatal(err)
	}
	var hosts []HostInfo
	for _, alias := range []string{"qa", "other", "QA", " qa ", "é", "e\u0301", "\x00"} {
		h, err := s.AddHost(ctx, alias, "https://example.test/__zeta/api", p.ID)
		if err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, h)
	}
	for _, h := range hosts {
		got, err := s.ResolveHost(ctx, &h.Alias)
		if err != nil || got != *settingsHost(h) {
			t.Fatalf("explicit %q=%+v %v", h.Alias, got, err)
		}
	}
	if _, err := s.ResolveHost(ctx, nil); !errors.Is(err, ErrNoCurrentHost) {
		t.Fatalf("explicit choice changed selection: %v", err)
	}
	if _, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: new("user"), CurrentHostSet: true, CurrentHost: &hosts[0].Alias}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ResolveHost(ctx, nil)
	if err != nil || got != *settingsHost(hosts[0]) {
		t.Fatalf("current=%+v %v", got, err)
	}
	explicit, err := s.ResolveHost(ctx, &hosts[1].Alias)
	if err != nil || explicit != *settingsHost(hosts[1]) {
		t.Fatalf("explicit override=%+v %v", explicit, err)
	}
	for _, alias := range []string{"missing", "Qa", " qa", "' OR 1=1 --"} {
		got, err := s.ResolveHost(ctx, &alias)
		if !errors.Is(err, ErrHostNotFound) || got != (HostContext{}) {
			t.Fatalf("unknown %q fell back: %+v %v", alias, got, err)
		}
	}
	for _, alias := range []string{"", " ", "\t\n", "\u2003"} {
		got, err := s.ResolveHost(ctx, &alias)
		if !errors.Is(err, ErrInvalidArgument) || got != (HostContext{}) {
			t.Fatalf("invalid %q fell back: %+v %v", alias, got, err)
		}
	}
	unchanged(t, s, before)
}

func TestResolveHostTracksChangesAndKeepsSnapshots(t *testing.T) {
	s, first, second := settingsStore(t)
	ctx := context.Background()
	if _, err := s.UpdateSettings(ctx, SettingsUpdate{CurrentHostSet: true, CurrentHost: &first.Alias}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.ResolveHost(ctx, nil)
	if err != nil || snapshot != *settingsHost(first) {
		t.Fatalf("initial=%+v %v", snapshot, err)
	}
	if _, err := s.UpdateSettings(ctx, SettingsUpdate{CurrentHostSet: true, CurrentHost: &second.Alias}); err != nil {
		t.Fatal(err)
	}
	current, err := s.ResolveHost(ctx, nil)
	if err != nil || current != *settingsHost(second) || snapshot != *settingsHost(first) {
		t.Fatalf("selection switch changed snapshot: %+v %v", current, err)
	}
	if _, err := s.UpdateSettings(ctx, SettingsUpdate{CurrentHostSet: true, CurrentHost: &first.Alias}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameHost(ctx, first.Alias, "renamed"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveHost(ctx, &first.Alias); !errors.Is(err, ErrHostNotFound) {
		t.Fatalf("old alias fell back: %v", err)
	}
	current, err = s.ResolveHost(ctx, nil)
	if err != nil || current.ID != first.ID || current.Alias != "renamed" {
		t.Fatalf("rename=%+v %v", current, err)
	}
	if _, err := s.UpdateHostURL(ctx, "renamed", "https://new.test/__admin/zeta/api"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetHostProject(ctx, "renamed", second.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameProject(ctx, second.ProjectID, "New project"); err != nil {
		t.Fatal(err)
	}
	want := HostContext{ID: first.ID, Alias: "renamed", BaseURL: "https://new.test/__admin/zeta/api", ProjectID: second.ProjectID, ProjectName: "New project"}
	current, err = s.ResolveHost(ctx, nil)
	if err != nil || current != want || snapshot != *settingsHost(first) {
		t.Fatalf("properties/snapshot=%+v %v", current, err)
	}
	explicit, err := s.ResolveHost(ctx, new("renamed"))
	if err != nil || explicit != want {
		t.Fatalf("new explicit alias=%+v %v", explicit, err)
	}
	if _, err := s.RemoveHost(ctx, "renamed"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveHost(ctx, nil); !errors.Is(err, ErrNoCurrentHost) {
		t.Fatalf("deleted selection: %v", err)
	}
	if _, err := s.ResolveHost(ctx, new("renamed")); !errors.Is(err, ErrHostNotFound) {
		t.Fatalf("deleted explicit alias: %v", err)
	}
	if got, err := s.ResolveHost(ctx, &second.Alias); err != nil || got.ID != second.ID {
		t.Fatalf("explicit after deletion=%+v %v", got, err)
	}
	if _, err := s.UpdateSettings(ctx, SettingsUpdate{CurrentHostSet: true, CurrentHost: &second.Alias}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateSettings(ctx, SettingsUpdate{CurrentHostSet: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveHost(ctx, nil); !errors.Is(err, ErrNoCurrentHost) {
		t.Fatalf("explicitly cleared selection: %v", err)
	}
}

func TestResolveHostExactInt64AndReopen(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.Update(ctx, func(c *Config) error {
		c.Projects = []Project{{ID: 9007199254740993, Name: "Large"}}
		c.Hosts = []Host{{ID: math.MaxInt64, Alias: "large", BaseURL: "https://large.test/__zeta/api", ProjectID: c.Projects[0].ID}}
		c.Settings.CurrentHostID = new(int64(math.MaxInt64))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []*string{nil, new("large")} {
		h, err := reopened.ResolveHost(ctx, alias)
		if err != nil || h.ID != math.MaxInt64 || h.ProjectID != 9007199254740993 {
			t.Fatalf("IDs rounded: %+v %v", h, err)
		}
		raw, err := json.Marshal(h)
		if err != nil || !strings.Contains(string(raw), "9223372036854775807") || !strings.Contains(string(raw), "9007199254740993") {
			t.Fatalf("serialized IDs=%s %v", raw, err)
		}
	}
}

func TestResolveHostReadErrorsAndCancellation(t *testing.T) {
	s, first, _ := settingsStore(t)
	ctx := context.Background()
	if _, err := s.UpdateSettings(ctx, SettingsUpdate{CurrentHostSet: true, CurrentHost: &first.Alias}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for _, alias := range []*string{nil, &first.Alias, new("missing")} {
		h, err := s.ResolveHost(cancelled, alias)
		if !errors.Is(err, context.Canceled) || h != (HostContext{}) {
			t.Fatalf("cancelled resolution=%+v %v", h, err)
		}
	}
	if _, err := s.ResolveHost(cancelled, new(" ")); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("validation priority=%v", err)
	}
	unchanged(t, s, before)
	if runtime.GOOS != "windows" {
		t.Run("read permission", func(t *testing.T) {
			if err := os.Chmod(s.path, 0); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(s.path, 0o600)
			if _, err := os.ReadFile(s.path); err == nil {
				t.Skip("user bypasses Unix permissions")
			}
			for _, alias := range []*string{nil, &first.Alias} {
				if h, err := s.ResolveHost(ctx, alias); !errors.Is(err, os.ErrPermission) || h != (HostContext{}) {
					t.Fatalf("read failure=%+v %v", h, err)
				}
			}
		})
	}
	cases := [][]byte{
		[]byte(`{"version":`),
		[]byte(strings.Replace(string(before), `"version": 1`, `"version": 99`, 1)),
		[]byte(strings.Replace(string(before), `"currentHostId": 1`, `"currentHostId": 999`, 1)),
	}
	for i, data := range cases {
		if err := os.WriteFile(s.path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, alias := range []*string{nil, &first.Alias, new("missing")} {
			h, err := s.ResolveHost(ctx, alias)
			if err == nil || h != (HostContext{}) || errors.Is(err, ErrHostNotFound) || errors.Is(err, ErrNoCurrentHost) {
				t.Fatalf("corrupt file case %d masked by host choice: %+v %v", i, h, err)
			}
			if i == 1 && !errors.Is(err, ErrUnsupportedVersion) {
				t.Fatalf("unsupported version=%v", err)
			}
			if i != 1 && !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("invalid configuration=%v", err)
			}
		}
		if _, err := s.ResolveHost(ctx, new(" ")); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("input priority over storage error=%v", err)
		}
		unchanged(t, s, data)
	}
}
