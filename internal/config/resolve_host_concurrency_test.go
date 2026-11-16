package config

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestResolveHostConcurrentSnapshots(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	versions := [2]Config{
		{Version: 1, Projects: []Project{{ID: 10, Name: "A1"}, {ID: 20, Name: "A2"}}, Hosts: []Host{
			{ID: 1, Alias: "explicit", BaseURL: "https://a1.test/__zeta/api", ProjectID: 10},
			{ID: 2, Alias: "other", BaseURL: "https://a2.test/__zeta/api", ProjectID: 20},
		}, Settings: Settings{CurrentHostID: new(int64(1))}},
		{Version: 1, Projects: []Project{{ID: 10, Name: "B1"}, {ID: 20, Name: "B2"}}, Hosts: []Host{
			{ID: 1, Alias: "explicit", BaseURL: "https://b1.test/__zeta/api", ProjectID: 20},
			{ID: 2, Alias: "other", BaseURL: "https://b2.test/__zeta/api", ProjectID: 10},
		}, Settings: Settings{CurrentHostID: new(int64(2))}},
	}
	if _, err := s.Update(ctx, func(c *Config) error { *c = versions[0]; return nil }); err != nil {
		t.Fatal(err)
	}
	writer, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	explicit := [2]HostContext{
		{ID: 1, Alias: "explicit", BaseURL: "https://a1.test/__zeta/api", ProjectID: 10, ProjectName: "A1"},
		{ID: 1, Alias: "explicit", BaseURL: "https://b1.test/__zeta/api", ProjectID: 20, ProjectName: "B2"},
	}
	current := [2]HostContext{explicit[0], {ID: 2, Alias: "other", BaseURL: "https://b2.test/__zeta/api", ProjectID: 10, ProjectName: "B1"}}
	start := make(chan struct{})
	results := make(chan error, 3)
	go func() {
		<-start
		for i := range 25 {
			if _, err := writer.Update(ctx, func(c *Config) error { *c = versions[(i+1)%2]; return nil }); err != nil {
				results <- err
				return
			}
		}
		results <- nil
	}()
	for _, alias := range []*string{nil, new("explicit")} {
		go func() {
			<-start
			want := current
			if alias != nil {
				want = explicit
			}
			for range 36 {
				got, err := s.ResolveHost(ctx, alias)
				if err != nil {
					results <- err
					return
				}
				if got != want[0] && got != want[1] {
					results <- fmt.Errorf("mixed snapshot: %+v", got)
					return
				}
			}
			results <- nil
		}()
	}
	close(start)
	for range 3 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	// После завершения записи следующий вызов видит последнюю версию.
	if got, err := s.ResolveHost(ctx, nil); err != nil || got != current[1] {
		t.Fatalf("final snapshot=%+v %v", got, err)
	}
}

func TestResolveHostReleasesLockBeforeHTTP(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	entered := make(chan string, 1)
	release := make(chan struct{})
	releaseHTTP := sync.OnceFunc(func() { close(release) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- r.URL.Path
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	defer releaseHTTP()
	p, err := s.CreateProject(ctx, "Project")
	if err != nil {
		t.Fatal(err)
	}
	h, err := s.AddHost(ctx, "qa", server.URL+"/__zeta/api", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateSettings(ctx, SettingsUpdate{CurrentHostSet: true, CurrentHost: &h.Alias}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.ResolveHost(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case path := <-entered:
		t.Fatalf("resolver unexpectedly made HTTP request: %s", path)
	default:
	}
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	finished := make(chan error, 1)
	go func() {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, snapshot.BaseURL+"/scenarios", nil)
		if err != nil {
			finished <- err
			return
		}
		response, err := client.Do(request)
		if err == nil {
			_, readErr := io.Copy(io.Discard, response.Body)
			closeErr := response.Body.Close()
			if response.StatusCode != http.StatusNoContent {
				err = fmt.Errorf("HTTP status %d", response.StatusCode)
			} else if readErr != nil {
				err = readErr
			} else {
				err = closeErr
			}
		}
		finished <- err
	}()
	select {
	case path := <-entered:
		if path != "/__zeta/api/scenarios" {
			t.Fatalf("request path=%s", path)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	other, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.UpdateHostURL(ctx, "qa", "https://changed.test/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	if _, err := other.RenameHost(ctx, "qa", "renamed"); err != nil {
		t.Fatal(err)
	}
	if _, err := other.UpdateSettings(ctx, SettingsUpdate{CurrentHostSet: true}); err != nil {
		t.Fatal(err)
	}
	if snapshot != *settingsHost(h) {
		t.Fatalf("pending HTTP snapshot changed: %+v", snapshot)
	}
	select {
	case err := <-finished:
		t.Fatalf("HTTP finished before release: %v", err)
	default:
	}
	releaseHTTP()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}
