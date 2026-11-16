package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRemoveHostConcurrentSameAlias(t *testing.T) {
	s, _, _, _ := removalStore(t)
	ctx := context.Background()
	other, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	type outcome struct {
		result HostRemoval
		err    error
	}
	results := make(chan outcome, 2)
	for _, store := range []*Store{s, other} {
		go func() { <-start; r, err := store.RemoveHost(ctx, "selected"); results <- outcome{r, err} }()
	}
	close(start)
	successes, missing := 0, 0
	for range 2 {
		value := <-results
		switch {
		case value.err == nil:
			successes++
			if value.result != (HostRemoval{RemovedHosts: 1, CurrentHostCleared: true}) {
				t.Fatalf("wrong success: %+v", value.result)
			}
		case errors.Is(value.err, ErrHostNotFound):
			missing++
			if value.result != (HostRemoval{}) {
				t.Fatalf("failed removal returned success: %+v", value.result)
			}
		default:
			t.Fatal(value.err)
		}
	}
	if successes != 1 || missing != 1 {
		t.Fatalf("successes=%d not found=%d", successes, missing)
	}
	saved, err := s.Load(ctx)
	if err != nil || len(saved.Hosts) != 2 || saved.Settings.CurrentHostID != nil || len(saved.Projects) != 2 || *saved.Settings.Username != "tester" {
		t.Fatalf("final state=%+v %v", saved, err)
	}
}

func TestRemoveHostConcurrentOtherChanges(t *testing.T) {
	s, p, _, _ := removalStore(t)
	ctx := context.Background()
	other, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	third, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 3)
	go func() {
		<-start
		r, err := s.RemoveHost(ctx, "selected")
		if err == nil && r != (HostRemoval{RemovedHosts: 1, CurrentHostCleared: true}) {
			err = fmt.Errorf("wrong removal result: %+v", r)
		}
		results <- err
	}()
	go func() {
		<-start
		_, err := other.UpdateHostURL(ctx, "foreign", "https://updated.test/__zeta/api")
		results <- err
	}()
	go func() {
		<-start
		_, err := third.AddHost(ctx, "new", "https://new.test/__zeta/api", p.ID)
		results <- err
	}()
	close(start)
	for range 3 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	hosts, err := s.ListHosts(ctx)
	if err != nil || len(hosts) != 3 {
		t.Fatalf("host updates lost: %+v %v", hosts, err)
	}
	aliases := map[string]HostInfo{}
	for _, host := range hosts {
		aliases[host.Alias] = host
		if host.Current {
			t.Fatalf("stale current host: %+v", host)
		}
	}
	if aliases["new"].Alias != "new" || aliases["foreign"].BaseURL != "https://updated.test/__zeta/api" || aliases["second"].Alias != "second" {
		t.Fatalf("independent change lost: %+v", hosts)
	}
}

func TestRemoveHostConcurrentSelectionChange(t *testing.T) {
	s, _, _, hosts := removalStore(t)
	ctx := context.Background()
	other, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	removal := make(chan struct {
		result HostRemoval
		err    error
	}, 1)
	selected := make(chan error, 1)
	removedBeforeSelection := false
	go func() {
		<-start
		r, err := s.RemoveHost(ctx, "selected")
		removal <- struct {
			result HostRemoval
			err    error
		}{r, err}
	}()
	go func() {
		<-start
		_, err := other.Update(ctx, func(c *Config) error {
			removedBeforeSelection = !slices.ContainsFunc(c.Hosts, func(h Host) bool { return h.ID == hosts[0].ID })
			c.Settings.CurrentHostID = &hosts[2].ID
			return nil
		})
		selected <- err
	}()
	close(start)
	r := <-removal
	if r.err != nil {
		t.Fatal(r.err)
	}
	if err := <-selected; err != nil {
		t.Fatal(err)
	}
	if r.result.RemovedHosts != 1 || r.result.CurrentHostCleared != removedBeforeSelection {
		t.Fatalf("result inconsistent with serialized order: %+v removed first=%v", r.result, removedBeforeSelection)
	}
	saved, err := s.Load(ctx)
	if err != nil || saved.Settings.CurrentHostID == nil || *saved.Settings.CurrentHostID != hosts[2].ID || len(saved.Hosts) != 2 {
		t.Fatalf("new selection lost: %+v %v", saved, err)
	}
}

func TestRemoveHostConcurrentProcesses(t *testing.T) {
	s, _, _, _ := removalStore(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	type outcome struct {
		output []byte
		err    error
	}
	results := make(chan outcome, 3)
	for range 3 {
		wg.Go(func() {
			command := exec.CommandContext(ctx, executable, "-test.run=^TestRemoveHostProcessHelper$", "-test.count=1")
			command.Env = append(os.Environ(), "ZETA_REMOVE_TEST_HELPER=1", "ZETA_REMOVE_TEST_PATH="+s.path)
			output, err := command.CombinedOutput()
			results <- outcome{output, err}
		})
	}
	wg.Wait()
	close(results)
	removed, missing := 0, 0
	for result := range results {
		if result.err != nil {
			t.Fatalf("subprocess: %v: %s", result.err, result.output)
		}
		switch {
		case strings.Contains(string(result.output), "REMOVED_CURRENT"):
			removed++
		case strings.Contains(string(result.output), "HOST_NOT_FOUND"):
			missing++
		default:
			t.Fatalf("missing subprocess outcome: %s", result.output)
		}
	}
	if removed != 1 || missing != 2 {
		t.Fatalf("process outcomes: removed=%d missing=%d", removed, missing)
	}
	saved, err := s.Load(context.Background())
	if err != nil || len(saved.Hosts) != 2 || saved.Settings.CurrentHostID != nil || len(saved.Projects) != 2 {
		t.Fatalf("process removal damaged configuration: %+v %v", saved, err)
	}
}

func TestRemoveHostProcessHelper(t *testing.T) {
	if os.Getenv("ZETA_REMOVE_TEST_HELPER") != "1" {
		t.Skip("subprocess helper")
	}
	s := &Store{path: os.Getenv("ZETA_REMOVE_TEST_PATH")}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := s.RemoveHost(ctx, "selected")
	switch {
	case err == nil:
		if result != (HostRemoval{RemovedHosts: 1, CurrentHostCleared: true}) {
			t.Fatalf("wrong success: %+v", result)
		}
		fmt.Println("REMOVED_CURRENT")
	case errors.Is(err, ErrHostNotFound):
		if result != (HostRemoval{}) {
			t.Fatalf("wrong error result: %+v", result)
		}
		fmt.Println("HOST_NOT_FOUND")
	default:
		t.Fatal(err)
	}
}
