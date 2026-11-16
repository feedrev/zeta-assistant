package config

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestConcurrentInstances(t *testing.T) {
	first := testStore(t)
	stores := []*Store{first}
	for range 3 {
		s, err := Open(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		stores = append(stores, s)
	}
	var wg sync.WaitGroup
	failures := make(chan error, len(stores))
	for _, s := range stores {
		wg.Go(func() {
			for range 15 {
				if _, err := s.Update(context.Background(), appendProject); err != nil {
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
	got, err := first.Load(context.Background())
	if err != nil || len(got.Projects) != 60 {
		t.Fatalf("lost update: projects=%d, error=%v", len(got.Projects), err)
	}
}

func TestConcurrentProcesses(t *testing.T) {
	s := testStore(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	failures := make(chan error, 4)
	for range 4 {
		wg.Go(func() {
			command := exec.CommandContext(ctx, executable, "-test.run=^TestConfigProcessHelper$", "-test.count=1")
			command.Env = append(os.Environ(), "ZETA_CONFIG_TEST_HELPER=1", "ZETA_CONFIG_TEST_PATH="+s.path, "ZETA_CONFIG_TEST_COUNT=10")
			if output, err := command.CombinedOutput(); err != nil {
				failures <- errors.New(err.Error() + ": " + string(output))
			}
		})
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	got, err := s.Load(context.Background())
	if err != nil || len(got.Projects) != 40 {
		t.Fatalf("process update lost: projects=%d, error=%v", len(got.Projects), err)
	}
}

func TestConfigProcessHelper(t *testing.T) {
	if os.Getenv("ZETA_CONFIG_TEST_HELPER") != "1" {
		t.Skip("subprocess helper")
	}
	count, err := strconv.Atoi(os.Getenv("ZETA_CONFIG_TEST_COUNT"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{path: os.Getenv("ZETA_CONFIG_TEST_PATH")}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for range count {
		if _, err := s.Update(ctx, appendProject); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLockCancellationAndRelease(t *testing.T) {
	first := testStore(t)
	second, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entered, proceed := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := first.Update(context.Background(), func(c *Config) error { close(entered); <-proceed; return appendProject(c) })
		done <- err
	}()
	<-entered
	for _, write := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		if write {
			_, err = second.Update(ctx, func(*Config) error { t.Error("edit ran without lock"); return nil })
		} else {
			_, err = second.Load(ctx)
		}
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("lock wait error=%v", err)
		}
	}
	close(proceed)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := second.Update(context.Background(), appendProject); err != nil {
		t.Fatal(err)
	}
	got, err := first.Load(context.Background())
	if err != nil || len(got.Projects) != 2 {
		t.Fatalf("lock not released: %+v, %v", got, err)
	}
}
