package localdb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"
)

func TestSearchLowerSQL(t *testing.T) {
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	for opening := 0; opening < 2; opening++ {
		db, err := Open(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxIdleConns(0)
		for _, tc := range []struct {
			input any
			want  *string
		}{
			{nil, nil},
			{"", new("")},
			{"Policy", new("policy")},
			{"Страхование Ё", new("страхование ё")},
			{"еЁ", new("её")},
			{"%_\\'\" \n", new("%_\\'\" \n")},
			{"До\x00После Ё POLICY", new("до\x00после ё policy")},
			{"\x00Ё\x00", new("\x00ё\x00")},
			{"Ée\u0301", new("ée\u0301")},
			{"Straße", new("straße")},
		} {
			var got sql.NullString
			if err := db.QueryRow("SELECT zeta_search_lower(?)", tc.input).Scan(&got); err != nil {
				t.Fatalf("opening %d, input %q: %v", opening, tc.input, err)
			}
			if got.Valid != (tc.want != nil) || (tc.want != nil && got.String != *tc.want) {
				t.Fatalf("opening %d, input %q: %+v, want %v", opening, tc.input, got, tc.want)
			}
		}
		var got string
		if err := db.QueryRow("SELECT zeta_search_lower(1)").Scan(&got); err == nil {
			t.Fatal("non-text SQL argument accepted")
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSearchLowerOpenRegistration(t *testing.T) {
	const helperEnv = "ZETA_SEARCH_REGISTRATION_HELPER"
	if mode := os.Getenv(helperEnv); mode != "" {
		switch mode {
		case "concurrent":
			testConcurrentSearchOpen(t)
		case "conflict":
			if err := sqlite.RegisterFunction("zeta_search_lower", &sqlite.FunctionImpl{
				NArgs: 1,
				Scalar: func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
					return "conflict", nil
				},
			}); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				db, err := Open(context.Background())
				if db != nil {
					db.Close()
					t.Fatal("failed registration returned a database")
				}
				if err == nil || !strings.Contains(err.Error(), "register SQLite search function") ||
					!strings.Contains(err.Error(), "already registered") {
					t.Fatalf("registration failure lost: %v", err)
				}
			}
			entries, err := os.ReadDir(os.Getenv("ZCODE_PLUGIN_DATA"))
			if err != nil || len(entries) != 0 {
				t.Fatalf("failed registration changed data directory: %v, %v", entries, err)
			}
		default:
			t.Fatalf("unknown helper mode %q", mode)
		}
		return
	}
	// Новый процесс проверяет самую первую регистрацию, независимо от порядка остальных тестов.
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"concurrent", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestSearchLowerOpenRegistration$", "-test.count=1")
			cmd.Env = append(os.Environ(), helperEnv+"="+mode)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", mode, err, output)
			}
		})
	}
}

func testConcurrentSearchOpen(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const workers = 8
	start := make(chan struct{})
	results := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			<-start
			err := func() error {
				db, err := Open(ctx)
				if err != nil {
					return err
				}
				defer db.Close()
				var got string
				err = db.QueryRowContext(ctx, "SELECT zeta_search_lower(?)", "Policy Ё\x00После").Scan(&got)
				if err != nil {
					return err
				}
				if got != "policy ё\x00после" {
					return fmt.Errorf("concurrent SQL result %q", got)
				}
				return nil
			}()
			results <- err
		}()
	}
	close(start)
	for i := 0; i < workers; i++ {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}
