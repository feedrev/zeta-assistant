package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

func TestConcurrentProjectCreation(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	failures := make(chan error, 4)
	for worker := range 4 {
		other, err := Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			for index := range 8 {
				if _, err := other.CreateProject(ctx, fmt.Sprintf("worker-%d-project-%d", worker, index)); err != nil {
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
	got, err := s.ListProjects(ctx)
	if err != nil || len(got.Projects) != 32 {
		t.Fatalf("projects lost: %+v %v", got, err)
	}
	for i, p := range got.Projects {
		if p.ID != int64(i+1) {
			t.Fatalf("ID collision or lost allocation: %+v", p)
		}
	}
}

func TestConcurrentProjectNameConflicts(t *testing.T) {
	first := testStore(t)
	ctx := context.Background()
	second, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stores := []*Store{first, second}
	run := func(edit func(*Store, int) error) {
		t.Helper()
		start := make(chan struct{})
		results := make(chan error, 2)
		for i, s := range stores {
			go func() { <-start; results <- edit(s, i) }()
		}
		close(start)
		successes, conflicts := 0, 0
		for range 2 {
			err := <-results
			switch {
			case err == nil:
				successes++
			case errors.Is(err, ErrProjectExists):
				conflicts++
			default:
				t.Fatal(err)
			}
		}
		if successes != 1 || conflicts != 1 {
			t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
		}
	}
	run(func(s *Store, _ int) error { _, err := s.CreateProject(ctx, "same"); return err })
	if _, err := first.CreateProject(ctx, "other"); err != nil {
		t.Fatal(err)
	}
	run(func(s *Store, i int) error { _, err := s.RenameProject(ctx, int64(i+1), "winner"); return err })
	var wg sync.WaitGroup
	failures := make(chan error, 2)
	for i, s := range stores {
		wg.Go(func() { _, err := s.RenameProject(ctx, int64(i+1), fmt.Sprintf("final-%d", i)); failures <- err })
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := first.ListProjects(ctx)
	if err != nil || len(got.Projects) != 2 || got.Projects[0].Name != "final-0" || got.Projects[1].Name != "final-1" {
		t.Fatalf("concurrent rename lost: %+v %v", got, err)
	}
}

func TestConcurrentProjectProcesses(t *testing.T) {
	s := testStore(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	failures := make(chan error, 3)
	for i := range 3 {
		wg.Go(func() {
			command := exec.CommandContext(ctx, executable, "-test.run=^TestProjectProcessHelper$", "-test.count=1")
			command.Env = append(os.Environ(), "ZETA_PROJECT_TEST_HELPER=1", "ZETA_PROJECT_TEST_PATH="+s.path, fmt.Sprintf("ZETA_PROJECT_TEST_WORKER=%d", i))
			if output, err := command.CombinedOutput(); err != nil {
				failures <- fmt.Errorf("project subprocess: %w: %s", err, output)
			}
		})
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	got, err := s.ListProjects(context.Background())
	if err != nil || len(got.Projects) != 18 {
		t.Fatalf("process updates lost: %+v %v", got, err)
	}
	for i, p := range got.Projects {
		if p.ID != int64(i+1) {
			t.Fatalf("process ID collision: %+v", p)
		}
	}
}

func TestProjectProcessHelper(t *testing.T) {
	if os.Getenv("ZETA_PROJECT_TEST_HELPER") != "1" {
		t.Skip("subprocess helper")
	}
	s := &Store{path: os.Getenv("ZETA_PROJECT_TEST_PATH")}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for i := range 6 {
		if _, err := s.CreateProject(ctx, fmt.Sprintf("process-%s-%d", os.Getenv("ZETA_PROJECT_TEST_WORKER"), i)); err != nil {
			t.Fatal(err)
		}
	}
}
