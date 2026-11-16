package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestConcurrentHostCreation(t *testing.T) {
	s, p, q := hostStore(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	failures := make(chan error, 4)
	for worker := range 4 {
		other, err := Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		target := p.ID
		if worker%2 != 0 {
			target = q.ID
		}
		wg.Go(func() {
			for i := range 8 {
				if _, err := other.AddHost(ctx, fmt.Sprintf("worker-%d-%d", worker, i), "https://same.test/__zeta/api", target); err != nil {
					failures <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	hosts, err := s.ListHosts(ctx)
	if err != nil || len(hosts) != 32 {
		t.Fatalf("hosts lost: %+v %v", hosts, err)
	}
	for i, h := range hosts {
		if h.ID != int64(i+1) || h.Current || (h.ProjectName != p.Name && h.ProjectName != q.Name) {
			t.Fatalf("mixed/duplicate host snapshot: %+v", h)
		}
	}
}

func TestConcurrentHostAliasConflicts(t *testing.T) {
	s, p, q := hostStore(t)
	ctx := context.Background()
	other, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run := func(calls []func() error) {
		t.Helper()
		start := make(chan struct{})
		results := make(chan error, len(calls))
		for _, call := range calls {
			go func() { <-start; results <- call() }()
		}
		close(start)
		successes, conflicts := 0, 0
		for range calls {
			err := <-results
			switch {
			case err == nil:
				successes++
			case errors.Is(err, ErrHostExists):
				conflicts++
			default:
				t.Fatal(err)
			}
		}
		if successes != 1 || conflicts != 1 {
			t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
		}
	}
	run([]func() error{
		func() error { _, err := s.AddHost(ctx, "shared", "https://same.test/__zeta/api", p.ID); return err },
		func() error { _, err := other.AddHost(ctx, "shared", "https://same.test/__zeta/api", q.ID); return err },
	})
	if _, err := s.AddHost(ctx, "second", "https://same.test/__zeta/api", p.ID); err != nil {
		t.Fatal(err)
	}
	run([]func() error{
		func() error { _, err := s.RenameHost(ctx, "shared", "winner"); return err },
		func() error { _, err := other.RenameHost(ctx, "second", "winner"); return err },
	})
	hosts, err := s.ListHosts(ctx)
	if err != nil || len(hosts) != 2 {
		t.Fatalf("conflicting operations changed count: %+v %v", hosts, err)
	}
	winners := 0
	for _, h := range hosts {
		if h.Alias == "winner" {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("alias not unique: %+v", hosts)
	}
}

func TestConcurrentHostPropertyChanges(t *testing.T) {
	s, p, q := hostStore(t)
	ctx := context.Background()
	original, err := s.AddHost(ctx, "selected", "https://old.test/__zeta/api", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, func(c *Config) error {
		c.Settings = Settings{Username: new("tester"), CurrentHostID: &original.ID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	other, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, targets := range [][2]int64{{p.ID, q.ID}, {p.ID, p.ID}, {q.ID, p.ID}} {
		start := make(chan struct{})
		type assignment struct {
			host   HostInfo
			err    error
			target int64
		}
		results := make(chan assignment, 2)
		for i, store := range []*Store{s, other} {
			go func() {
				<-start
				h, err := store.SetHostProject(ctx, "selected", targets[i])
				results <- assignment{h, err, targets[i]}
			}()
		}
		close(start)
		for range 2 {
			result := <-results
			expectedName := p.Name
			if result.target == q.ID {
				expectedName = q.Name
			}
			if result.err != nil || result.host.ID != original.ID || !result.host.Current || result.host.ProjectID != result.target || result.host.ProjectName != expectedName {
				t.Fatalf("mixed assignment snapshot: %+v", result)
			}
		}
	}
	start := make(chan struct{})
	failures := make(chan error, 2)
	go func() { <-start; _, err := s.SetHostProject(ctx, "selected", q.ID); failures <- err }()
	go func() {
		<-start
		_, err := other.UpdateHostURL(ctx, "selected", "https://updated.test/__admin/zeta/api")
		failures <- err
	}()
	close(start)
	for range 2 {
		if err := <-failures; err != nil {
			t.Fatal(err)
		}
	}
	hosts, err := s.ListHosts(ctx)
	if err != nil || len(hosts) != 1 || hosts[0].ID != original.ID || !hosts[0].Current || hosts[0].ProjectID != q.ID || hosts[0].BaseURL != "https://updated.test/__admin/zeta/api" {
		t.Fatalf("independent update lost: %+v %v", hosts, err)
	}
	start = make(chan struct{})
	go func() { <-start; _, err := s.RenameProject(ctx, p.ID, "Renamed project"); failures <- err }()
	go func() { <-start; _, err := other.SetHostProject(ctx, "selected", p.ID); failures <- err }()
	close(start)
	for range 2 {
		if err := <-failures; err != nil {
			t.Fatal(err)
		}
	}
	hosts, err = s.ListHosts(ctx)
	if err != nil || hosts[0].ProjectID != p.ID || hosts[0].ProjectName != "Renamed project" {
		t.Fatalf("project rename/association lost: %+v %v", hosts, err)
	}
	saved, err := s.Load(ctx)
	if err != nil || *saved.Settings.Username != "tester" || *saved.Settings.CurrentHostID != original.ID {
		t.Fatalf("selection changed: %+v %v", saved.Settings, err)
	}
}

func TestConcurrentHostProcesses(t *testing.T) {
	s, p, _ := hostStore(t)
	ctx := context.Background()
	first, err := s.AddHost(ctx, "selected", "https://same.test/__zeta/api", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, func(c *Config) error { c.Settings.CurrentHostID = &first.ID; return nil }); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	timeout, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	failures := make(chan error, 3)
	for i := range 3 {
		wg.Go(func() {
			command := exec.CommandContext(timeout, executable, "-test.run=^TestHostProcessHelper$", "-test.count=1")
			command.Env = append(os.Environ(), "ZETA_HOST_TEST_HELPER=1", "ZETA_HOST_TEST_PATH="+s.path, "ZETA_HOST_TEST_PROJECT="+strconv.FormatInt(p.ID, 10), fmt.Sprintf("ZETA_HOST_TEST_WORKER=%d", i))
			if output, err := command.CombinedOutput(); err != nil {
				failures <- fmt.Errorf("host subprocess: %w: %s", err, output)
			}
		})
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	hosts, err := s.ListHosts(ctx)
	if err != nil || len(hosts) != 19 {
		t.Fatalf("process updates lost: %+v %v", hosts, err)
	}
	for i, h := range hosts {
		if h.ID != int64(i+1) || h.Current != (h.ID == first.ID) {
			t.Fatalf("ID/current changed: %+v", h)
		}
	}
}

func TestHostProcessHelper(t *testing.T) {
	if os.Getenv("ZETA_HOST_TEST_HELPER") != "1" {
		t.Skip("subprocess helper")
	}
	s := &Store{path: os.Getenv("ZETA_HOST_TEST_PATH")}
	project, err := strconv.ParseInt(os.Getenv("ZETA_HOST_TEST_PROJECT"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for i := range 6 {
		if _, err := s.AddHost(ctx, fmt.Sprintf("process-%s-%d", os.Getenv("ZETA_HOST_TEST_WORKER"), i), "https://same.test/__zeta/api", project); err != nil {
			t.Fatal(err)
		}
	}
}
