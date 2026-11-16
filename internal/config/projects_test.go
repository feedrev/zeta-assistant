package config

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestProjectsLifecycleGroupingAndReopen(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	empty, err := s.ListProjects(ctx)
	if err != nil || empty.Projects == nil || len(empty.Projects) != 0 {
		t.Fatalf("initial=%+v error=%v", empty, err)
	}
	if _, err := os.Stat(s.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("list wrote config: %v", err)
	}
	first, err := s.CreateProject(ctx, "First")
	if err != nil || first.ID != 1 {
		t.Fatalf("first=%+v error=%v", first, err)
	}
	unused, err := s.CreateProject(ctx, "Empty")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject(ctx, "Other")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Update(ctx, func(c *Config) error {
		c.Projects = []Project{other, unused, first}
		c.Hosts = []Host{
			{ID: 9, Alias: "later", BaseURL: "https://example.test/__zeta/api", ProjectID: first.ID},
			{ID: 4, Alias: "other", BaseURL: "https://other.test/__zeta/api", ProjectID: other.ID},
			{ID: 3, Alias: "earlier", BaseURL: "https://example.test/__admin/zeta/api", ProjectID: first.ID},
		}
		c.Settings = Settings{Username: new("user"), CurrentHostID: new(int64(9))}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := s.RenameProject(ctx, first.ID, "Новое имя")
	if err != nil || renamed != (Project{ID: first.ID, Name: "Новое имя"}) {
		t.Fatalf("rename=%+v error=%v", renamed, err)
	}
	same, err := s.RenameProject(ctx, first.ID, renamed.Name)
	if err != nil || same != renamed {
		t.Fatalf("rename to self=%+v error=%v", same, err)
	}
	after, err := s.Load(ctx)
	if err != nil || !reflect.DeepEqual(after.Hosts, before.Hosts) || !reflect.DeepEqual(after.Settings, before.Settings) {
		t.Fatalf("rename changed host relations/settings: %+v %v", after, err)
	}
	want := ProjectListing{Projects: []ProjectHosts{
		{ID: first.ID, Name: renamed.Name, Hosts: []ProjectHost{
			{ID: 3, Alias: "earlier", BaseURL: "https://example.test/__admin/zeta/api"},
			{ID: 9, Alias: "later", BaseURL: "https://example.test/__zeta/api", Current: true},
		}},
		{ID: unused.ID, Name: unused.Name, Hosts: []ProjectHost{}},
		{ID: other.ID, Name: other.Name, Hosts: []ProjectHost{{ID: 4, Alias: "other", BaseURL: "https://other.test/__zeta/api"}}},
	}}
	data, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ListProjects(ctx)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("listing=%+v want=%+v error=%v", got, want, err)
	}
	got.Projects[0].Hosts[0].Alias = "changed snapshot"
	unchanged(t, s, data)
	reopened, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err = reopened.ListProjects(ctx)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("reopened=%+v error=%v", got, err)
	}
	for _, field := range []string{`"current":`, `"projectName":`} {
		if bytes.Contains(data, []byte(field)) {
			t.Fatalf("computed field persisted: %s", field)
		}
	}
	created, err := reopened.CreateProject(ctx, "Fourth")
	if err != nil || created.ID != 4 {
		t.Fatalf("create after reopen=%+v error=%v", created, err)
	}
	final, err := s.Load(ctx)
	if err != nil || !reflect.DeepEqual(final.Hosts, before.Hosts) || !reflect.DeepEqual(final.Settings, before.Settings) {
		t.Fatalf("create changed relations: %+v %v", final, err)
	}
}

func TestProjectNamesAndAtomicErrors(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	names := []string{"Name", "name", " Name ", "é", "e\u0301", strings.Repeat("😀", 128), "x'); DROP TABLE projects; --", "with\x00NUL", "\x00"}
	for _, name := range names {
		p, err := s.CreateProject(ctx, name)
		if err != nil || p.ID <= 0 || p.Name != name {
			t.Fatalf("name=%q project=%+v error=%v", name, p, err)
		}
	}
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", " ", "\t\n", "\u2003", strings.Repeat("😀", 129), strings.Repeat("a", 129), string([]byte{0xff})} {
		if p, err := s.CreateProject(ctx, name); !errors.Is(err, ErrInvalidArgument) || p != (Project{}) {
			t.Fatalf("invalid create %q: %+v %v", name, p, err)
		}
		if p, err := s.RenameProject(ctx, 1, name); !errors.Is(err, ErrInvalidArgument) || p != (Project{}) {
			t.Fatalf("invalid rename %q: %+v %v", name, p, err)
		}
	}
	for _, id := range []int64{0, -1} {
		if _, err := s.RenameProject(ctx, id, "other"); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid ID=%d: %v", id, err)
		}
	}
	if _, err := s.CreateProject(ctx, "Name"); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("duplicate create: %v", err)
	}
	if _, err := s.RenameProject(ctx, 2, "Name"); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("rename collision: %v", err)
	}
	if _, err := s.RenameProject(ctx, 999, "Name"); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("missing project must precede collision: %v", err)
	}
	unchanged(t, s, before)
	// Общая проверка документа использует те же правила имён, что операции.
	if _, err := s.Load(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestProjectIDAllocation(t *testing.T) {
	for _, tt := range []struct {
		name string
		ids  []int64
		want int64
	}{
		{"empty", nil, 1},
		{"holes", []int64{8, 1, 3}, 9},
		{"exact large ID", []int64{9007199254740993, 2}, 9007199254740994},
		{"last sequential ID", []int64{math.MaxInt64 - 1}, math.MaxInt64},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := testStore(t)
			_, err := s.Update(context.Background(), func(c *Config) error {
				for i, id := range tt.ids {
					c.Projects = append(c.Projects, Project{ID: id, Name: string(rune('a' + i))})
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := s.CreateProject(context.Background(), "new")
			if err != nil || p.ID != tt.want {
				t.Fatalf("created=%+v want ID=%d error=%v", p, tt.want, err)
			}
			renamed, err := s.RenameProject(context.Background(), p.ID, "renamed")
			if err != nil || renamed.ID != p.ID || renamed.Name != "renamed" {
				t.Fatalf("exact ID lost on rename: %+v %v", renamed, err)
			}
		})
	}
	t.Run("MaxInt64 uses random free ID", func(t *testing.T) {
		s := testStore(t)
		_, err := s.Update(context.Background(), func(c *Config) error {
			c.Projects = []Project{{ID: math.MaxInt64, Name: "largest"}, {ID: 1, Name: "one"}, {ID: 2, Name: "two"}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		used := map[int64]bool{math.MaxInt64: true, 1: true, 2: true}
		for _, name := range []string{"new-a", "new-b", "new-c"} {
			p, err := s.CreateProject(context.Background(), name)
			if err != nil || p.ID <= 0 || p.ID > 1<<62 || used[p.ID] {
				t.Fatalf("random project=%+v error=%v", p, err)
			}
			used[p.ID] = true
		}
		reopened, err := Open(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		listing, err := reopened.ListProjects(context.Background())
		if err != nil || len(listing.Projects) != len(used) {
			t.Fatalf("large IDs after reopen=%+v error=%v", listing, err)
		}
		for _, p := range listing.Projects {
			if !used[p.ID] {
				t.Fatalf("ID changed: %d", p.ID)
			}
		}
	})
}

func TestProjectRandomAllocationCollisionsAndErrors(t *testing.T) {
	projects := []Project{{ID: math.MaxInt64}, {ID: 1}, {ID: 2}}
	var data bytes.Buffer
	for _, candidate := range []uint64{0, 1, 2} {
		if err := binary.Write(&data, binary.LittleEndian, candidate); err != nil {
			t.Fatal(err)
		}
	}
	id, err := allocateProjectID(projects, &data)
	if err != nil || id != 3 {
		t.Fatalf("collision handling=%d %v", id, err)
	}
	var maximum [8]byte
	binary.LittleEndian.PutUint64(maximum[:], math.MaxUint64)
	if id, err := allocateProjectID(projects, bytes.NewReader(maximum[:])); err != nil || id != 1<<62 {
		t.Fatalf("positive range=%d %v", id, err)
	}
	if _, err := allocateProjectID(projects, bytes.NewReader(make([]byte, 800))); err == nil {
		t.Fatal("100 occupied candidates accepted")
	}
	if _, err := allocateProjectID(projects, bytes.NewReader([]byte{1})); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("random read error lost: %v", err)
	}
	if id, err := allocateProjectID([]Project{{ID: 42}}, nil); err != nil || id != 43 {
		t.Fatalf("sequential allocation used randomness: %d %v", id, err)
	}
}

func TestProjectOperationsStorageFailures(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.CreateProject(ctx, "saved"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if p, err := s.CreateProject(cancelled, "new"); !errors.Is(err, context.Canceled) || p != (Project{}) {
		t.Fatalf("cancelled create=%+v %v", p, err)
	}
	if p, err := s.RenameProject(cancelled, 1, "new"); !errors.Is(err, context.Canceled) || p != (Project{}) {
		t.Fatalf("cancelled rename=%+v %v", p, err)
	}
	if _, err := s.ListProjects(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled list: %v", err)
	}
	if _, err := s.CreateProject(cancelled, " "); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("validation priority: %v", err)
	}
	unchanged(t, s, before)
	broken := []byte(`{"version":1`)
	if err := os.WriteFile(s.path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, "new"); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("corrupt create: %v", err)
	}
	if _, err := s.RenameProject(ctx, 1, "new"); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("corrupt rename: %v", err)
	}
	if _, err := s.ListProjects(ctx); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("corrupt list: %v", err)
	}
	unchanged(t, s, broken)
}

func TestStoredProjectNameErrorIsConfigurationError(t *testing.T) {
	s := testStore(t)
	_, err := s.Update(context.Background(), func(c *Config) error {
		c.Projects = []Project{{ID: 1, Name: " "}}
		return nil
	})
	if !errors.Is(err, ErrInvalidConfig) || errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("stored data misclassified as operation arguments: %v", err)
	}
}
