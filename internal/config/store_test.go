package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	t.Setenv("ZCODE_PLUGIN_DATA", filepath.Join(t.TempDir(), "данные с пробелами", "nested"))
	s, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func populated() Config {
	id := int64(math.MaxInt64)
	username := "тестировщик"
	return Config{
		Version:  currentVersion,
		Projects: []Project{{ID: 9007199254740993, Name: " Billing "}},
		Hosts:    []Host{{ID: id, Alias: " qa ", BaseURL: "https://example.test/prefix/__zeta/api/", ProjectID: 9007199254740993}},
		Settings: Settings{Username: &username, CurrentHostID: &id},
	}
}

func seed(t *testing.T, s *Store) []byte {
	t.Helper()
	if _, err := s.Update(context.Background(), func(c *Config) error { *c = populated(); return nil }); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func unchanged(t *testing.T, s *Store, before []byte) {
	t.Helper()
	got, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(got, before) {
		t.Fatalf("saved configuration changed: %q, %v", got, err)
	}
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(s.path), ".config-*.tmp"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("temporary files remain: %v, %v", matches, err)
	}
}

func TestInitialConfigurationAndFirstWrite(t *testing.T) {
	s := testStore(t)
	got, err := s.Load(context.Background())
	if err != nil || !reflect.DeepEqual(got, emptyConfig()) {
		t.Fatalf("initial=%+v error=%v", got, err)
	}
	if _, err := os.Stat(s.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load wrote configuration: %v", err)
	}
	if _, err := s.Update(context.Background(), func(*Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"version":1,"projects":[],"hosts":[],"settings":{"username":null,"currentHostId":null}}`
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil || compact.String() != want {
		t.Fatalf("initial JSON=%s error=%v", data, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(s.path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("private file mode: %v, %v", info, err)
		}
	}
}

func TestSaveReopenExactInt64AndIndependentSnapshots(t *testing.T) {
	s := testStore(t)
	data := seed(t, s)
	if !bytes.Contains(data, []byte("9007199254740993")) || !bytes.Contains(data, []byte("9223372036854775807")) {
		t.Fatalf("IDs rounded: %s", data)
	}
	for _, forbidden := range []string{`"current":`, `"projectName":`} {
		if bytes.Contains(data, []byte(forbidden)) {
			t.Fatalf("computed field stored: %s", forbidden)
		}
	}
	reopened, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Load(context.Background())
	if err != nil || !reflect.DeepEqual(got, populated()) {
		t.Fatalf("reopened=%+v error=%v", got, err)
	}
	got.Projects[0].Name = "changed snapshot"
	*got.Settings.Username = "changed username"
	again, err := s.Load(context.Background())
	if err != nil || !reflect.DeepEqual(again, populated()) {
		t.Fatalf("snapshot leaked: %+v, %v", again, err)
	}
	unchanged(t, s, data)
}

func TestInvalidJSONIsNotResetOrOverwritten(t *testing.T) {
	valid, _ := json.Marshal(populated())
	cases := map[string][]byte{
		"empty": {}, "broken": []byte(`{"version":`), "null": []byte(`null`),
		"array": []byte(`[]`), "trailing": append(append([]byte{}, valid...), []byte(` {}`)...),
		"unsupported version":    bytes.Replace(valid, []byte(`"version":1`), []byte(`"version":2`), 1),
		"missing settings":       []byte(`{"version":1,"projects":[],"hosts":[]}`),
		"null settings":          []byte(`{"version":1,"projects":[],"hosts":[],"settings":null}`),
		"missing nullable field": []byte(`{"version":1,"projects":[],"hosts":[],"settings":{"username":null}}`),
		"duplicate key":          bytes.Replace(valid, []byte(`"version":1`), []byte(`"version":2,"version":1`), 1),
		"nested duplicate":       bytes.Replace(valid, []byte(`"alias":`), []byte(`"alias":"hidden","alias":`), 1),
		"unknown field":          bytes.Replace(valid, []byte(`"version":1`), []byte(`"extra":true,"version":1`), 1),
		"computed field":         bytes.Replace(valid, []byte(`"alias":`), []byte(`"current":true,"alias":`), 1),
		"fractional ID":          bytes.Replace(valid, []byte(`"id":9223372036854775807`), []byte(`"id":1.5`), 1),
		"overflow ID":            bytes.Replace(valid, []byte(`9223372036854775807`), []byte(`9223372036854775808`), 1),
		"invalid UTF8":           {0xff},
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			if err := os.WriteFile(s.path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(context.Background()); err == nil {
				t.Fatal("invalid file accepted")
			}
			called := false
			_, err := s.Update(context.Background(), func(*Config) error { called = true; return nil })
			if err == nil || called {
				t.Fatalf("invalid file reached edit: %v, %v", called, err)
			}
			if name == "unsupported version" && !errors.Is(err, ErrUnsupportedVersion) {
				t.Fatalf("version error lost: %v", err)
			}
			unchanged(t, s, data)
		})
	}
}

func TestIntegrityValidationPreservesSavedFile(t *testing.T) {
	cases := map[string]func(*Config){
		"missing project":        func(c *Config) { c.Hosts[0].ProjectID = 1 },
		"missing current host":   func(c *Config) { c.Settings.CurrentHostID = new(int64(1)) },
		"duplicate project ID":   func(c *Config) { c.Projects = append(c.Projects, Project{ID: c.Projects[0].ID, Name: "other"}) },
		"duplicate project name": func(c *Config) { c.Projects = append(c.Projects, Project{ID: 2, Name: c.Projects[0].Name}) },
		"duplicate host ID":      func(c *Config) { h := c.Hosts[0]; h.Alias = "other"; c.Hosts = append(c.Hosts, h) },
		"duplicate alias":        func(c *Config) { h := c.Hosts[0]; h.ID = 2; c.Hosts = append(c.Hosts, h) },
		"nonpositive ID":         func(c *Config) { c.Hosts[0].ID = 0 },
		"empty name":             func(c *Config) { c.Projects[0].Name = " \t" },
		"long name":              func(c *Config) { c.Projects[0].Name = strings.Repeat("я", 129) },
		"blank alias":            func(c *Config) { c.Hosts[0].Alias = " " },
		"invalid username":       func(c *Config) { c.Settings.Username = new("../user") },
		"invalid URL":            func(c *Config) { c.Hosts[0].BaseURL = "https://user:secret@example.test/__zeta/api" },
		"invalid port":           func(c *Config) { c.Hosts[0].BaseURL = "https://example.test:65536/__zeta/api" },
		"invalid API path":       func(c *Config) { c.Hosts[0].BaseURL = "https://example.test/api" },
		"null collection":        func(c *Config) { c.Hosts = nil },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			before := seed(t, s)
			if _, err := s.Update(context.Background(), func(c *Config) error { edit(c); return nil }); !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("validation error=%v", err)
			}
			unchanged(t, s, before)
			broken := populated()
			edit(&broken)
			data, _ := json.Marshal(broken)
			if err := os.WriteFile(s.path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Load(context.Background()); !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("invalid file accepted: %v", err)
			}
			unchanged(t, s, data)
		})
	}
}

func TestFailedEditAndCancellationPreserveSavedFile(t *testing.T) {
	s := testStore(t)
	before := seed(t, s)
	failure := errors.New("edit failed")
	if _, err := s.Update(context.Background(), func(c *Config) error { c.Projects[0].Name = "changed"; return failure }); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	unchanged(t, s, before)
	ctx, cancel := context.WithCancel(context.Background())
	_, err := s.Update(ctx, func(c *Config) error { c.Projects[0].Name = "cancelled"; cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	unchanged(t, s, before)
	if _, err := s.Update(context.Background(), nil); err == nil {
		t.Fatal("nil edit accepted")
	}
	if _, err := s.Update(context.Background(), func(c *Config) error { c.Settings.Username = nil; return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestReadAndLockErrors(t *testing.T) {
	t.Run("configuration directory", func(t *testing.T) {
		s := testStore(t)
		if err := os.Mkdir(s.path, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Load(context.Background()); err == nil {
			t.Fatal("directory accepted as configuration")
		}
	})
	t.Run("lock directory", func(t *testing.T) {
		s := testStore(t)
		if err := os.Remove(s.path + ".lock"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(s.path+".lock", 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Load(context.Background()); err == nil {
			t.Fatal("directory accepted as lock")
		}
	})
	t.Run("parent is file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(path, []byte("unrelated"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ZCODE_PLUGIN_DATA", path)
		if _, err := Open(context.Background()); err == nil {
			t.Fatal("file accepted as data directory")
		}
	})
}

func TestWriteFailuresPreservePreviousConfiguration(t *testing.T) {
	s := testStore(t)
	before := seed(t, s)
	failure := errors.New("replacement failed")
	err := writeFile(context.Background(), s.path, []byte("complete temporary contents"), func(from, to string) error {
		data, err := os.ReadFile(from)
		if err != nil || string(data) != "complete temporary contents" || to != s.path || filepath.Dir(from) != filepath.Dir(to) {
			t.Fatalf("publication boundary: %q %v", data, err)
		}
		unchangedBytes, err := os.ReadFile(to)
		if err != nil || !bytes.Equal(unchangedBytes, before) {
			t.Fatal("old file changed before publication")
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("replacement error lost: %v", err)
	}
	unchanged(t, s, before)
	if _, err := s.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Run("real replacement error", func(t *testing.T) {
		target := filepath.Join(filepath.Dir(s.path), "blocked")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeFile(context.Background(), target, []byte("new"), replaceFile); err == nil {
			t.Fatal("directory replaced")
		}
		unchanged(t, s, before)
	})
}

func TestPermissionErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission checks")
	}
	s := testStore(t)
	before := seed(t, s)
	t.Run("read", func(t *testing.T) {
		if err := os.Chmod(s.path, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(s.path, 0o600)
		if _, err := os.ReadFile(s.path); err == nil {
			t.Skip("user bypasses Unix permissions")
		}
		if _, err := s.Load(context.Background()); err == nil {
			t.Fatal("read permission error hidden")
		}
	})
	t.Run("write", func(t *testing.T) {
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
		_, err = s.Update(context.Background(), func(c *Config) error { c.Settings.Username = nil; return nil })
		if err == nil {
			t.Fatal("write permission error hidden")
		}
	})
	unchanged(t, s, before)
}

func appendProject(c *Config) error {
	id := int64(len(c.Projects) + 1)
	c.Projects = append(c.Projects, Project{ID: id, Name: fmt.Sprintf("project-%d", id)})
	return nil
}

func TestUnsupportedFutureFormat(t *testing.T) {
	s := testStore(t)
	data := []byte(`{"version":2,"futureSettings":{}}`)
	if err := os.WriteFile(s.path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(context.Background()); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("unsupported format error=%v", err)
	}
	unchanged(t, s, data)
}

func TestDirectorySyncFailureReportsPublishedConfiguration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory sync is Unix-specific")
	}
	s := testStore(t)
	seed(t, s)
	updated := populated()
	updated.Settings.Username = nil
	data, err := json.Marshal(updated)
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Dir(s.path)
	moved := directory + "-moved"
	err = writeFile(context.Background(), s.path, data, func(from, to string) error {
		if err := replaceFile(from, to); err != nil {
			return err
		}
		return os.Rename(directory, moved)
	})
	if !errors.Is(err, ErrCommitUncertain) {
		t.Fatalf("published state not reported: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(moved, "config.json"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("published file damaged: %q, %v", got, err)
	}
}
