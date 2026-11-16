package config

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func hostStore(t *testing.T) (*Store, Project, Project) {
	t.Helper()
	s := testStore(t)
	a, err := s.CreateProject(context.Background(), "First")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateProject(context.Background(), "Other")
	if err != nil {
		t.Fatal(err)
	}
	return s, a, b
}

func TestHostOperationsLifecycleAndReopen(t *testing.T) {
	s, project, otherProject := hostStore(t)
	ctx := context.Background()
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer endpoint.Close()
	url := endpoint.URL + "/__admin/zeta/api"
	empty, err := s.ListHosts(ctx)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("initial hosts=%+v error=%v", empty, err)
	}
	first, err := s.AddHost(ctx, " qa ' ", url, project.ID)
	if err != nil || first.Current || first.ProjectName != project.Name || first.ProjectID != project.ID {
		t.Fatalf("added=%+v %v", first, err)
	}
	if _, err := s.Update(ctx, func(c *Config) error {
		c.Settings = Settings{Username: new("tester"), CurrentHostID: &first.ID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	second, err := s.AddHost(ctx, "other", url, otherProject.ID)
	if err != nil || second.ID == first.ID || second.Current {
		t.Fatalf("same URL rejected or selected: %+v %v", second, err)
	}
	snapshot := first
	renamed, err := s.RenameHost(ctx, first.Alias, "renamed")
	if err != nil || renamed.ID != first.ID || !renamed.Current || renamed.BaseURL != url || renamed.ProjectID != project.ID {
		t.Fatalf("rename=%+v %v", renamed, err)
	}
	same, err := s.RenameHost(ctx, "renamed", "renamed")
	if err != nil || same != renamed {
		t.Fatalf("rename to self=%+v %v", same, err)
	}
	assigned, err := s.SetHostProject(ctx, "renamed", otherProject.ID)
	if err != nil || assigned.ID != first.ID || !assigned.Current || assigned.ProjectName != otherProject.Name || assigned.BaseURL != url {
		t.Fatalf("assignment=%+v %v", assigned, err)
	}
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := s.SetHostProject(ctx, "renamed", otherProject.ID)
	if err != nil || repeated != assigned {
		t.Fatalf("same assignment=%+v %v", repeated, err)
	}
	unchanged(t, s, before)
	newURL := strings.Replace(endpoint.URL, "http://", "HTTP://", 1) + "/proxy/%61/__zeta/api/"
	updated, err := s.UpdateHostURL(ctx, "renamed", newURL)
	wantContext := HostContext{ID: first.ID, Alias: "renamed", BaseURL: newURL, ProjectID: otherProject.ID, ProjectName: otherProject.Name}
	if err != nil || updated != wantContext {
		t.Fatalf("URL update=%+v want=%+v error=%v", updated, wantContext, err)
	}
	if same, err := s.UpdateHostURL(ctx, "renamed", newURL); err != nil || same != updated {
		t.Fatalf("same URL update=%+v %v", same, err)
	}
	raw, err := json.Marshal(updated)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, exists := fields["current"]; exists || len(fields) != 5 {
		t.Fatalf("URL result shape=%s", raw)
	}
	if snapshot.Alias != first.Alias || snapshot.BaseURL != url || snapshot.ProjectID != project.ID {
		t.Fatal("earlier result mutated")
	}
	if _, err := s.RenameProject(ctx, otherProject.ID, "Renamed project"); err != nil {
		t.Fatal(err)
	}
	hosts, err := s.ListHosts(ctx)
	want := []HostInfo{
		{ID: first.ID, Alias: "renamed", BaseURL: newURL, Current: true, ProjectID: otherProject.ID, ProjectName: "Renamed project"},
		{ID: second.ID, Alias: second.Alias, BaseURL: url, ProjectID: otherProject.ID, ProjectName: "Renamed project"},
	}
	if err != nil || !reflect.DeepEqual(hosts, want) {
		t.Fatalf("listing=%+v error=%v", hosts, err)
	}
	c, err := s.Load(ctx)
	if err != nil || c.Settings.CurrentHostID == nil || *c.Settings.CurrentHostID != first.ID || *c.Settings.Username != "tester" {
		t.Fatalf("selection/settings changed: %+v %v", c.Settings, err)
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(`"current":`)) || bytes.Contains(data, []byte(`"projectName":`)) {
		t.Fatalf("computed data persisted: %s", data)
	}
	if _, err := s.Update(ctx, func(c *Config) error { c.Hosts[0], c.Hosts[1] = c.Hosts[1], c.Hosts[0]; return nil }); err != nil {
		t.Fatal(err)
	}
	reordered, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hosts, err = reopened.ListHosts(ctx)
	if err != nil || !reflect.DeepEqual(hosts, want) {
		t.Fatalf("reopened/sorted=%+v %v", hosts, err)
	}
	unchanged(t, s, reordered)
	groups, err := s.ListProjects(ctx)
	if err != nil || len(groups.Projects[0].Hosts) != 0 || len(groups.Projects[1].Hosts) != 2 || !groups.Projects[1].Hosts[0].Current {
		t.Fatalf("project grouping=%+v %v", groups, err)
	}
	if requests.Load() != 0 {
		t.Fatalf("local operations sent %d HTTP requests", requests.Load())
	}
}

func TestHostAliasesAndAtomicErrors(t *testing.T) {
	s, p, _ := hostStore(t)
	ctx := context.Background()
	url := "https://example.test/__zeta/api"
	for _, alias := range []string{"qa", "QA", " qa ", "x'); DROP TABLE hosts; --", "é", "e\u0301", "\x00", "with\x00NUL", strings.Repeat("я", 2048)} {
		h, err := s.AddHost(ctx, alias, url, p.ID)
		if err != nil || h.Alias != alias {
			t.Fatalf("alias %q changed/rejected: %+v %v", alias, h, err)
		}
	}
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"", " ", "\t\n", "\u2003"} {
		if _, err := s.AddHost(ctx, alias, url, p.ID); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("add invalid alias=%q: %v", alias, err)
		}
		if _, err := s.RenameHost(ctx, alias, "new"); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("rename source=%q: %v", alias, err)
		}
		if _, err := s.RenameHost(ctx, "qa", alias); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("rename target=%q: %v", alias, err)
		}
		if _, err := s.SetHostProject(ctx, alias, p.ID); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("set alias=%q: %v", alias, err)
		}
		if _, err := s.UpdateHostURL(ctx, alias, url); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("update alias=%q: %v", alias, err)
		}
	}
	cases := []struct {
		call func() error
		want error
	}{
		{func() error { _, err := s.AddHost(ctx, "qa", url, p.ID); return err }, ErrHostExists},
		{func() error { _, err := s.AddHost(ctx, "qa", url, 999); return err }, ErrProjectNotFound},
		{func() error { _, err := s.AddHost(ctx, "new", url, 0); return err }, ErrInvalidArgument},
		{func() error { _, err := s.RenameHost(ctx, "qa", "QA"); return err }, ErrHostExists},
		{func() error { _, err := s.RenameHost(ctx, "missing", "QA"); return err }, ErrHostNotFound},
		{func() error { _, err := s.SetHostProject(ctx, "missing", p.ID); return err }, ErrHostNotFound},
		{func() error { _, err := s.SetHostProject(ctx, "missing", 999); return err }, ErrProjectNotFound},
		{func() error { _, err := s.SetHostProject(ctx, "qa", -1); return err }, ErrInvalidArgument},
		{func() error { _, err := s.UpdateHostURL(ctx, "missing", url); return err }, ErrHostNotFound},
		{func() error { _, err := s.UpdateHostURL(ctx, "missing", "bad"); return err }, ErrInvalidArgument},
	}
	for i, tt := range cases {
		if err := tt.call(); !errors.Is(err, tt.want) {
			t.Fatalf("case %d: %v want %v", i, err, tt.want)
		}
	}
	unchanged(t, s, before)
}

func TestHostExactIDsAndAllocation(t *testing.T) {
	for _, tt := range []struct {
		name string
		ids  []int64
		want int64
	}{
		{"empty", nil, 1}, {"holes", []int64{9, 1, 4}, 10},
		{"large exact ID", []int64{9007199254740993}, 9007199254740994},
		{"last sequential ID", []int64{math.MaxInt64 - 1}, math.MaxInt64},
		{"random after MaxInt64", []int64{math.MaxInt64, 1, 2}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := testStore(t)
			ctx := context.Background()
			projectID := int64(9007199254740993)
			_, err := s.Update(ctx, func(c *Config) error {
				c.Projects = []Project{{ID: projectID, Name: "Large"}}
				for i, id := range tt.ids {
					c.Hosts = append(c.Hosts, Host{ID: id, Alias: string(rune('a' + i)), BaseURL: "https://old.test/__zeta/api", ProjectID: projectID})
				}
				if len(tt.ids) > 0 {
					c.Settings.CurrentHostID = &c.Hosts[0].ID
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			h, err := s.AddHost(ctx, "new", "https://new.test/__zeta/api", projectID)
			if err != nil || h.ProjectID != projectID || (tt.want != 0 && h.ID != tt.want) || (tt.want == 0 && (h.ID <= 0 || h.ID > 1<<62)) {
				t.Fatalf("allocation=%+v error=%v", h, err)
			}
			for _, id := range tt.ids {
				if h.ID == id {
					t.Fatalf("ID collision %d", id)
				}
			}
			renamed, err := s.RenameHost(ctx, "new", "renamed")
			if err != nil || renamed.ID != h.ID || renamed.ProjectID != projectID {
				t.Fatalf("rename lost IDs: %+v %v", renamed, err)
			}
			updated, err := s.UpdateHostURL(ctx, "renamed", "https://updated.test/__admin/zeta/api")
			if err != nil || updated.ID != h.ID || updated.ProjectID != projectID {
				t.Fatalf("update lost IDs: %+v %v", updated, err)
			}
			assigned, err := s.SetHostProject(ctx, "renamed", projectID)
			if err != nil || assigned.ID != h.ID || assigned.ProjectID != projectID {
				t.Fatalf("assignment lost IDs: %+v %v", assigned, err)
			}
			reopened, err := Open(ctx)
			if err != nil {
				t.Fatal(err)
			}
			hosts, err := reopened.ListHosts(ctx)
			if err != nil || len(hosts) != len(tt.ids)+1 {
				t.Fatalf("reopen=%+v %v", hosts, err)
			}
			found := false
			for _, host := range hosts {
				if host.ID == h.ID {
					found = host.Alias == "renamed" && host.ProjectID == projectID
				}
			}
			if !found {
				t.Fatal("exact host ID lost on reopen")
			}
		})
	}
	var random bytes.Buffer
	for _, value := range []uint64{0, 1, 2} {
		if err := binary.Write(&random, binary.LittleEndian, value); err != nil {
			t.Fatal(err)
		}
	}
	occupied := []Host{{ID: math.MaxInt64}, {ID: 1}, {ID: 2}}
	if id, err := allocateHostID(occupied, &random); err != nil || id != 3 {
		t.Fatalf("collision handling=%d %v", id, err)
	}
	if _, err := allocateHostID(occupied, bytes.NewReader([]byte{1})); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("random error=%v", err)
	}
}

func TestHostOperationsStorageFailures(t *testing.T) {
	s, p, other := hostStore(t)
	ctx := context.Background()
	if _, err := s.AddHost(ctx, "qa", "https://example.test/__zeta/api", p.ID); err != nil {
		t.Fatal(err)
	}
	operations := func(ctx context.Context) []func() error {
		return []func() error{
			func() error { _, err := s.AddHost(ctx, "new", "https://new.test/__zeta/api", p.ID); return err },
			func() error { _, err := s.RenameHost(ctx, "qa", "renamed"); return err },
			func() error { _, err := s.SetHostProject(ctx, "qa", other.ID); return err },
			func() error { _, err := s.UpdateHostURL(ctx, "qa", "https://updated.test/__zeta/api"); return err },
		}
	}
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for i, call := range operations(cancelled) {
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled operation %d: %v", i, err)
		}
	}
	if _, err := s.ListHosts(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled list: %v", err)
	}
	unchanged(t, s, before)
	if runtime.GOOS != "windows" {
		t.Run("write failures", func(t *testing.T) {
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
			for i, call := range operations(ctx) {
				if err := call(); err == nil {
					t.Fatalf("write error hidden in operation %d", i)
				}
			}
			unchanged(t, s, before)
		})
	}
	broken := []byte(`{"version":`)
	if err := os.WriteFile(s.path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	for i, call := range operations(ctx) {
		if err := call(); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("corrupt configuration operation %d: %v", i, err)
		}
	}
	if _, err := s.ListHosts(ctx); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("corrupt list: %v", err)
	}
	unchanged(t, s, broken)
}

func TestStoredHostValidationIsConfigurationError(t *testing.T) {
	for _, edit := range []func(*Host){
		func(h *Host) { h.Alias = " " },
		func(h *Host) { h.BaseURL = "https://example.test/not-api" },
	} {
		s, p, _ := hostStore(t)
		if _, err := s.AddHost(context.Background(), "qa", "https://example.test/__zeta/api", p.ID); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(s.path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Update(context.Background(), func(c *Config) error { edit(&c.Hosts[0]); return nil })
		if !errors.Is(err, ErrInvalidConfig) || errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("stored host validation misclassified: %v", err)
		}
		unchanged(t, s, before)
	}
}
