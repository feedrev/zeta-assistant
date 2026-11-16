package config

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync/atomic"
	"testing"
)

func settingsStore(t *testing.T) (*Store, HostInfo, HostInfo) {
	t.Helper()
	s, p, q := hostStore(t)
	first, err := s.AddHost(context.Background(), "qa", "https://qa.test/__zeta/api", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.AddHost(context.Background(), "other", "https://other.test/__zeta/api", q.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s, first, second
}

func settingsHost(host HostInfo) *HostContext {
	return &HostContext{ID: host.ID, Alias: host.Alias, BaseURL: host.BaseURL, ProjectID: host.ProjectID, ProjectName: host.ProjectName}
}

func TestSettingsEmptyConfigurationAndReadOnlyUpdate(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	for _, read := range []func() (SettingsInfo, error){
		func() (SettingsInfo, error) { return s.GetSettings(ctx) },
		func() (SettingsInfo, error) { return s.UpdateSettings(ctx, SettingsUpdate{}) },
		func() (SettingsInfo, error) {
			return s.UpdateSettings(ctx, SettingsUpdate{Username: new("../ignored"), CurrentHost: new("missing")})
		},
	} {
		got, err := read()
		if err != nil || got != (SettingsInfo{}) {
			t.Fatalf("empty settings=%+v %v", got, err)
		}
		raw, err := json.Marshal(got)
		if err != nil || string(raw) != `{"username":null,"currentHost":null}` {
			t.Fatalf("null result=%s %v", raw, err)
		}
	}
	if _, err := os.Stat(s.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty read/update created config: %v", err)
	}
	got, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, CurrentHostSet: true})
	if err != nil || got != (SettingsInfo{}) {
		t.Fatalf("initial explicit clear=%+v %v", got, err)
	}
	if _, err := os.Stat(s.path); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsPartialUpdatesAndReopen(t *testing.T) {
	s, first, second := settingsStore(t)
	ctx := context.Background()
	firstContext, secondContext := settingsHost(first), settingsHost(second)
	for _, tt := range []struct {
		name   string
		update SettingsUpdate
		want   SettingsInfo
	}{
		{"both", SettingsUpdate{UsernameSet: true, Username: new("fed"), CurrentHostSet: true, CurrentHost: &first.Alias}, SettingsInfo{Username: new("fed"), CurrentHost: firstContext}},
		{"username", SettingsUpdate{UsernameSet: true, Username: new("другое имя")}, SettingsInfo{Username: new("другое имя"), CurrentHost: firstContext}},
		{"host", SettingsUpdate{CurrentHostSet: true, CurrentHost: &second.Alias}, SettingsInfo{Username: new("другое имя"), CurrentHost: secondContext}},
		{"omitted", SettingsUpdate{}, SettingsInfo{Username: new("другое имя"), CurrentHost: secondContext}},
		{"ignored values", SettingsUpdate{Username: new(""), CurrentHost: new("missing")}, SettingsInfo{Username: new("другое имя"), CurrentHost: secondContext}},
		{"clear username", SettingsUpdate{UsernameSet: true}, SettingsInfo{CurrentHost: secondContext}},
		{"restore username", SettingsUpdate{UsernameSet: true, Username: new(".user.name")}, SettingsInfo{Username: new(".user.name"), CurrentHost: secondContext}},
		{"clear host", SettingsUpdate{CurrentHostSet: true}, SettingsInfo{Username: new(".user.name")}},
		{"clear both", SettingsUpdate{UsernameSet: true, CurrentHostSet: true}, SettingsInfo{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.UpdateSettings(ctx, tt.update)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("update=%+v want=%+v error=%v", got, tt.want, err)
			}
			reopened, err := Open(ctx)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := reopened.GetSettings(ctx)
			if err != nil || !reflect.DeepEqual(saved, tt.want) {
				t.Fatalf("reopened=%+v want=%+v error=%v", saved, tt.want, err)
			}
		})
	}
}

func TestSettingsInvalidUpdatesAreAtomic(t *testing.T) {
	s, first, second := settingsStore(t)
	ctx := context.Background()
	if _, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: new("before"), CurrentHostSet: true, CurrentHost: &first.Alias}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", " ", "\t\n", "\u2003", ".", "..", "a/b", "a\\b", "/root", "C:\\root", "user\x00name"} {
		for _, target := range []*string{&second.Alias, nil} {
			got, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: &name, CurrentHostSet: true, CurrentHost: target})
			if !errors.Is(err, ErrInvalidArgument) || got != (SettingsInfo{}) {
				t.Fatalf("invalid username %q: %+v %v", name, got, err)
			}
		}
	}
	for _, alias := range []string{"", " ", "\t", "missing", "Qa", " qa"} {
		for _, name := range []*string{new("after"), nil} {
			got, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: name, CurrentHostSet: true, CurrentHost: &alias})
			want := ErrHostNotFound
			if alias == "" || alias == " " || alias == "\t" {
				want = ErrInvalidArgument
			}
			if !errors.Is(err, want) || got != (SettingsInfo{}) {
				t.Fatalf("invalid currentHost %q: %+v %v", alias, got, err)
			}
		}
	}
	unchanged(t, s, before)
	_, err = s.Update(ctx, func(c *Config) error { c.Settings.Username = new("../invalid"); return nil })
	if !errors.Is(err, ErrInvalidConfig) || errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("stored username error misclassified: %v", err)
	}
	unchanged(t, s, before)
}

func TestSettingsTrackHostChanges(t *testing.T) {
	s, first, second := settingsStore(t)
	ctx := context.Background()
	snapshot, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: new("user"), CurrentHostSet: true, CurrentHost: &first.Alias})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameHost(ctx, first.Alias, "renamed"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSettings(ctx)
	if err != nil || got.CurrentHost == nil || got.CurrentHost.ID != first.ID || got.CurrentHost.Alias != "renamed" {
		t.Fatalf("rename lost selection: %+v %v", got, err)
	}
	if _, err := s.UpdateHostURL(ctx, "renamed", "https://new.test/__admin/zeta/api"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetHostProject(ctx, "renamed", second.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameProject(ctx, second.ProjectID, "New project name"); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetSettings(ctx)
	if err != nil || got.CurrentHost.BaseURL != "https://new.test/__admin/zeta/api" || got.CurrentHost.ProjectID != second.ProjectID || got.CurrentHost.ProjectName != "New project name" {
		t.Fatalf("stale host context: %+v %v", got, err)
	}
	if snapshot.CurrentHost.Alias != first.Alias || snapshot.CurrentHost.BaseURL != first.BaseURL || snapshot.CurrentHost.ProjectID != first.ProjectID {
		t.Fatal("previous settings snapshot mutated")
	}
	if _, err := s.RemoveHost(ctx, second.Alias); err != nil {
		t.Fatal(err)
	}
	same, err := s.GetSettings(ctx)
	if err != nil || !reflect.DeepEqual(same, got) {
		t.Fatalf("non-current deletion changed settings: %+v %v", same, err)
	}
	if _, err := s.RemoveHost(ctx, "renamed"); err != nil {
		t.Fatal(err)
	}
	final, err := s.GetSettings(ctx)
	if err != nil || final.CurrentHost != nil || final.Username == nil || *final.Username != "user" {
		t.Fatalf("current deletion settings=%+v %v", final, err)
	}
}

func TestSettingsExactIDsAndSnapshotOwnership(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	const id = int64(math.MaxInt64)
	if _, err := s.Update(ctx, func(c *Config) error {
		c.Projects = []Project{{ID: 9007199254740993, Name: "Large"}}
		c.Hosts = []Host{{ID: id, Alias: "large", BaseURL: "https://example.test/__zeta/api", ProjectID: c.Projects[0].ID}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	username := "original"
	got, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: &username, CurrentHostSet: true, CurrentHost: new("large")})
	if err != nil || got.CurrentHost == nil || got.CurrentHost.ID != id || got.CurrentHost.ProjectID != 9007199254740993 {
		t.Fatalf("IDs rounded: %+v %v", got, err)
	}
	username = "changed input"
	if *got.Username != "original" {
		t.Fatal("result aliases input pointer")
	}
	*got.Username = "changed result"
	got.CurrentHost.Alias = "changed snapshot"
	saved, err := s.GetSettings(ctx)
	if err != nil || *saved.Username != "original" || saved.CurrentHost.Alias != "large" {
		t.Fatalf("snapshot leaked into saved settings: %+v %v", saved, err)
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(document["settings"], &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings) != 2 || string(settings["currentHostId"]) != "9223372036854775807" || string(settings["username"]) != `"original"` {
		t.Fatalf("stored settings shape=%s", document["settings"])
	}
}

func TestSettingsStorageErrorsAndNoExternalOperations(t *testing.T) {
	s, first, _ := settingsStore(t)
	ctx := context.Background()
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer endpoint.Close()
	if _, err := s.UpdateHostURL(ctx, first.Alias, endpoint.URL+"/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	initial, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: new("new-user"), CurrentHostSet: true, CurrentHost: &first.Alias})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.GetSettings(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled get: %v", err)
	}
	for _, update := range []SettingsUpdate{{}, {UsernameSet: true}, {UsernameSet: true, Username: new("after"), CurrentHostSet: true}} {
		got, err := s.UpdateSettings(cancelled, update)
		if !errors.Is(err, context.Canceled) || got != (SettingsInfo{}) {
			t.Fatalf("cancelled update=%+v %v", got, err)
		}
	}
	if _, err := s.UpdateSettings(cancelled, SettingsUpdate{UsernameSet: true, Username: new(".")}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("validation priority: %v", err)
	}
	unchanged(t, s, before)
	if runtime.GOOS != "windows" {
		t.Run("write failure and read-only empty update", func(t *testing.T) {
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
			got, err := s.UpdateSettings(ctx, SettingsUpdate{})
			if err != nil || !reflect.DeepEqual(got, initial) {
				t.Fatalf("empty update attempted a write: %+v %v", got, err)
			}
			got, err = s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: new("after"), CurrentHostSet: true})
			if err == nil || got != (SettingsInfo{}) {
				t.Fatalf("write error hidden: %+v %v", got, err)
			}
			unchanged(t, s, before)
		})
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(s.path), "new-user")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("username directory created: %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("settings sent %d HTTP requests", requests.Load())
	}
	broken := []byte(`{"version":`)
	if err := os.WriteFile(s.path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSettings(ctx); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("corrupt get: %v", err)
	}
	for _, update := range []SettingsUpdate{{}, {UsernameSet: true}} {
		if got, err := s.UpdateSettings(ctx, update); !errors.Is(err, ErrInvalidConfig) || got != (SettingsInfo{}) {
			t.Fatalf("corrupt update=%+v %v", got, err)
		}
	}
	unchanged(t, s, broken)
}
