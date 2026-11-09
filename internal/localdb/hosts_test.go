package localdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
)

func TestHostLifecycle(t *testing.T) {
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	ctx := context.Background()
	db, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	projectID := createTestProject(t, db).ID
	var requests atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer endpoint.Close()
	baseURL := endpoint.URL + "/__admin/zeta/api"

	hosts, err := ListHosts(ctx, db)
	if err != nil || hosts == nil || len(hosts) != 0 {
		t.Fatalf("empty list = %+v, %v; want non-nil empty slice", hosts, err)
	}
	first, err := AddHost(ctx, db, "qa", baseURL, projectID)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID <= 0 || first.Alias != "qa" || first.BaseURL != baseURL || first.Current {
		t.Fatalf("unexpected added host: %+v", first)
	}
	if _, err := db.Exec("UPDATE settings SET username = 'tester', current_host_id = ? WHERE id = 1", first.ID); err != nil {
		t.Fatal(err)
	}
	second, err := AddHost(ctx, db, "другой ' alias", baseURL, projectID)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID == first.ID || second.Current || second.Alias != "другой ' alias" {
		t.Fatalf("unexpected second host: %+v", second)
	}
	renamed, err := RenameHost(ctx, db, "qa", "renamed")
	if err != nil {
		t.Fatal(err)
	}
	first.Alias, first.Current = "renamed", true
	if !reflect.DeepEqual(renamed, first) {
		t.Fatalf("rename = %+v; want %+v", renamed, first)
	}
	same, err := RenameHost(ctx, db, "renamed", "renamed")
	if err != nil || !reflect.DeepEqual(same, renamed) {
		t.Fatalf("rename to same alias = %+v, %v", same, err)
	}
	want := []Host{first, second}
	hosts, err = ListHosts(ctx, db)
	if err != nil || !reflect.DeepEqual(hosts, want) {
		t.Fatalf("list = %+v, %v; want %+v", hosts, err, want)
	}
	var username string
	var selected int64
	if err := db.QueryRow("SELECT username, current_host_id FROM settings WHERE id = 1").Scan(&username, &selected); err != nil {
		t.Fatal(err)
	}
	if username != "tester" || selected != first.ID {
		t.Fatalf("settings changed: %q, %d", username, selected)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	hosts, err = ListHosts(ctx, reopened)
	if err != nil || !reflect.DeepEqual(hosts, want) {
		t.Fatalf("list after reopen = %+v, %v; want %+v", hosts, err, want)
	}
	if requests.Load() != 0 {
		t.Fatalf("local host operations made %d HTTP requests", requests.Load())
	}
}

func TestHostErrors(t *testing.T) {
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	db, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	projectID := createTestProject(t, db).ID
	ctx := context.Background()
	baseURL := "https://example.test/__zeta/api"
	first, err := AddHost(ctx, db, "qa", baseURL, projectID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := AddHost(ctx, db, "other", baseURL, projectID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AddHost(ctx, db, "qa", baseURL, projectID); !errors.Is(err, ErrHostExists) {
		t.Fatalf("duplicate add: %v", err)
	}
	if _, err := RenameHost(ctx, db, "qa", "other"); !errors.Is(err, ErrHostExists) {
		t.Fatalf("rename collision: %v", err)
	}
	if _, err := RenameHost(ctx, db, "missing", "new"); !errors.Is(err, ErrHostNotFound) {
		t.Fatalf("missing host: %v", err)
	}
	for _, alias := range []string{"", " ", "\t\n", "\u2003"} {
		if _, err := AddHost(ctx, db, alias, baseURL, projectID); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid add alias %q: %v", alias, err)
		}
		if _, err := RenameHost(ctx, db, alias, "new"); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid source alias %q: %v", alias, err)
		}
		if _, err := RenameHost(ctx, db, "qa", alias); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid target alias %q: %v", alias, err)
		}
	}
	hosts, err := ListHosts(ctx, db)
	if err != nil || len(hosts) != 2 || !reflect.DeepEqual(hosts, []Host{first, second}) {
		t.Fatalf("failed operations changed hosts: %+v, %v", hosts, err)
	}
}

func TestHostBaseURLValidation(t *testing.T) {
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	db, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	projectID := createTestProject(t, db).ID
	for i, baseURL := range []string{
		"http://127.0.0.1:8081/__admin/zeta/api",
		"https://example.test/__zeta/api",
		"https://example.test/proxy/__zeta/api/",
		"http://[::1]:8081/__admin/zeta/api",
		"HTTP://example.test/__admin/zeta/api",
	} {
		host, err := AddHost(context.Background(), db, fmt.Sprintf("host-%d", i), baseURL, projectID)
		if err != nil || host.BaseURL != baseURL {
			t.Fatalf("valid URL %q: %+v, %v", baseURL, host, err)
		}
	}
	for _, baseURL := range []string{
		"", "/__zeta/api", "//example.test/__zeta/api",
		"ftp://example.test/__zeta/api", "http:///__zeta/api",
		"https://example.test", "https://example.test/__zeta",
		"https://example.test/__zeta/api/extra",
		"https://example.test/__zeta/api?secret=value",
		"https://example.test/__zeta/api?",
		"https://example.test/__zeta/api#fragment",
		"https://example.test/__zeta/api#",
		"https://user:pass@example.test/__zeta/api",
		"https://user@example.test/__zeta/api",
		"https://@example.test/__zeta/api",
		"http:opaque", "https://example.test:bad/__zeta/api",
		"https://example.test:65536/__zeta/api",
		"https://example.test:0/__zeta/api",
		"https://example.test/%broken/__zeta/api",
	} {
		if _, err := AddHost(context.Background(), db, "invalid", baseURL, projectID); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid URL %q: %v", baseURL, err)
		}
	}
	if count := queryInt(t, db, "SELECT count(*) FROM hosts"); count != 5 {
		t.Fatalf("invalid URLs created registrations: %d hosts", count)
	}
}

func TestHostCaseAndExactAlias(t *testing.T) {
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	db, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	projectID := createTestProject(t, db).ID
	for _, alias := range []string{"qa", "QA", " qa ", "x'); DROP TABLE hosts; --"} {
		host, err := AddHost(context.Background(), db, alias, "https://example.test/__zeta/api", projectID)
		if err != nil || host.Alias != alias {
			t.Fatalf("alias %q was normalized or rejected: %+v, %v", alias, host, err)
		}
	}
}

func TestConcurrentHostAlias(t *testing.T) {
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	first, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	projectID := createTestProject(t, first).ID
	second, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, db := range []*sql.DB{first, second} {
		go func() {
			<-start
			_, err := AddHost(context.Background(), db, "qa", "https://example.test/__zeta/api", projectID)
			results <- err
		}()
	}
	close(start)
	success, collision := 0, 0
	for range 2 {
		err := <-results
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrHostExists):
			collision++
		default:
			t.Fatal(err)
		}
	}
	if success != 1 || collision != 1 {
		t.Fatalf("concurrent add: %d successes, %d collisions", success, collision)
	}
}

func TestHostStorageFailures(t *testing.T) {
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	db, err := Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	projectID := createTestProject(t, db).ID
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := AddHost(ctx, db, "qa", "https://example.test/__zeta/api", projectID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled add: %v", err)
	}
	if _, err := ListHosts(ctx, db); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled list: %v", err)
	}
	if _, err := RenameHost(ctx, db, "qa", "new"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled rename: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := AddHost(context.Background(), db, "qa", "https://example.test/__zeta/api", projectID); err == nil {
		t.Fatal("closed database accepted add")
	}
	if _, err := ListHosts(context.Background(), db); err == nil {
		t.Fatal("closed database returned successful list")
	}
	if _, err := RenameHost(context.Background(), db, "qa", "new"); err == nil {
		t.Fatal("closed database accepted rename")
	}
}
