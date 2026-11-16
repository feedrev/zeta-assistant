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

func TestSettingsConcurrentPartialUpdates(t *testing.T) {
	s, first, second := settingsStore(t)
	ctx := context.Background()
	other, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: new("before"), CurrentHostSet: true, CurrentHost: &first.Alias}); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		settings SettingsInfo
		err      error
	}
	for round := range 8 {
		username := fmt.Sprintf("user-%d", round)
		target := second.Alias
		if round%2 != 0 {
			target = first.Alias
		}
		start := make(chan struct{})
		users := make(chan outcome, 1)
		hosts := make(chan outcome, 1)
		go func() {
			<-start
			got, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: &username})
			users <- outcome{got, err}
		}()
		go func() {
			<-start
			got, err := other.UpdateSettings(ctx, SettingsUpdate{CurrentHostSet: true, CurrentHost: &target})
			hosts <- outcome{got, err}
		}()
		close(start)
		u, h := <-users, <-hosts
		if u.err != nil || h.err != nil || u.settings.Username == nil || *u.settings.Username != username || h.settings.CurrentHost == nil || h.settings.CurrentHost.Alias != target {
			t.Fatalf("partial results: user=%+v host=%+v", u, h)
		}
		final, err := s.GetSettings(ctx)
		if err != nil || final.Username == nil || *final.Username != username || final.CurrentHost == nil || final.CurrentHost.Alias != target {
			t.Fatalf("partial update lost: %+v %v", final, err)
		}
	}
}

func TestSettingsConcurrentPairedUpdates(t *testing.T) {
	s, first, second := settingsStore(t)
	ctx := context.Background()
	other, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for round := range 6 {
		start := make(chan struct{})
		results := make(chan error, 2)
		for i, store := range []*Store{s, other} {
			go func() {
				<-start
				target := first
				if i == 1 {
					target = second
				}
				username := fmt.Sprintf("user-%d-%d", round, i)
				got, err := store.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: &username, CurrentHostSet: true, CurrentHost: &target.Alias})
				if err == nil && (got.Username == nil || *got.Username != username || got.CurrentHost == nil || got.CurrentHost.ID != target.ID) {
					err = fmt.Errorf("mixed update snapshot: %+v", got)
				}
				results <- err
			}()
		}
		close(start)
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		final, err := s.GetSettings(ctx)
		if err != nil || final.Username == nil || final.CurrentHost == nil {
			t.Fatalf("final settings=%+v %v", final, err)
		}
		valid := (*final.Username == fmt.Sprintf("user-%d-0", round) && final.CurrentHost.ID == first.ID) || (*final.Username == fmt.Sprintf("user-%d-1", round) && final.CurrentHost.ID == second.ID)
		if !valid {
			t.Fatalf("mixed pair persisted: %+v", final)
		}
	}
}

func TestSettingsConcurrentHostChanges(t *testing.T) {
	for _, action := range []string{"rename", "remove"} {
		t.Run(action, func(t *testing.T) {
			s, first, second := settingsStore(t)
			ctx := context.Background()
			other, err := Open(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: new("before"), CurrentHostSet: true, CurrentHost: &second.Alias}); err != nil {
				t.Fatal(err)
			}
			start := make(chan struct{})
			type outcome struct {
				settings SettingsInfo
				err      error
			}
			settings := make(chan outcome, 1)
			changed := make(chan error, 1)
			go func() {
				<-start
				got, err := s.UpdateSettings(ctx, SettingsUpdate{UsernameSet: true, Username: new("after"), CurrentHostSet: true, CurrentHost: &first.Alias})
				settings <- outcome{got, err}
			}()
			go func() {
				<-start
				var err error
				if action == "rename" {
					_, err = other.RenameHost(ctx, first.Alias, "renamed")
				} else {
					_, err = other.RemoveHost(ctx, first.Alias)
				}
				changed <- err
			}()
			close(start)
			result := <-settings
			if err := <-changed; err != nil {
				t.Fatal(err)
			}
			final, err := s.GetSettings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if result.err == nil {
				if result.settings.Username == nil || *result.settings.Username != "after" || result.settings.CurrentHost == nil || result.settings.CurrentHost.ID != first.ID || *final.Username != "after" {
					t.Fatalf("successful update lost: result=%+v final=%+v", result, final)
				}
				if action == "rename" {
					if final.CurrentHost == nil || final.CurrentHost.ID != first.ID || final.CurrentHost.Alias != "renamed" {
						t.Fatalf("rename lost selection: %+v", final)
					}
				} else if final.CurrentHost != nil {
					t.Fatalf("deleted host remains selected: %+v", final)
				}
			} else {
				if !errors.Is(result.err, ErrHostNotFound) || result.settings != (SettingsInfo{}) || final.Username == nil || *final.Username != "before" || final.CurrentHost == nil || final.CurrentHost.ID != second.ID {
					t.Fatalf("failed update partially persisted: result=%+v final=%+v", result, final)
				}
			}
		})
	}
}

func TestSettingsConcurrentProcesses(t *testing.T) {
	s, _, second := settingsStore(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	failures := make(chan error, 2)
	for _, role := range []string{"username", "host"} {
		wg.Go(func() {
			command := exec.CommandContext(ctx, executable, "-test.run=^TestSettingsProcessHelper$", "-test.count=1")
			command.Env = append(os.Environ(), "ZETA_SETTINGS_TEST_HELPER=1", "ZETA_SETTINGS_TEST_PATH="+s.path, "ZETA_SETTINGS_TEST_ROLE="+role, "ZETA_SETTINGS_TEST_ALIAS="+second.Alias)
			if output, err := command.CombinedOutput(); err != nil {
				failures <- fmt.Errorf("settings subprocess: %w: %s", err, output)
			}
		})
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	final, err := s.GetSettings(context.Background())
	if err != nil || final.Username == nil || *final.Username != "process-user" || final.CurrentHost == nil || final.CurrentHost.ID != second.ID {
		t.Fatalf("process update lost: %+v %v", final, err)
	}
}

func TestSettingsProcessHelper(t *testing.T) {
	if os.Getenv("ZETA_SETTINGS_TEST_HELPER") != "1" {
		t.Skip("subprocess helper")
	}
	s := &Store{path: os.Getenv("ZETA_SETTINGS_TEST_PATH")}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var update SettingsUpdate
	switch role := os.Getenv("ZETA_SETTINGS_TEST_ROLE"); role {
	case "username":
		update = SettingsUpdate{UsernameSet: true, Username: new("process-user")}
	case "host":
		update = SettingsUpdate{CurrentHostSet: true, CurrentHost: new(os.Getenv("ZETA_SETTINGS_TEST_ALIAS"))}
	default:
		t.Fatalf("unexpected role %q", role)
	}
	if _, err := s.UpdateSettings(ctx, update); err != nil {
		t.Fatal(err)
	}
}
