package localtools

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"zeta-assistant/internal/localdb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"modernc.org/sqlite"
)

// Подменяем только число изменённых строк драйвера. SQLite выполняет настоящую
// транзакцию: создать больше 2^53 строк индекса в тесте непрактично.
type hostCountDriver struct {
	dsn   string
	count int64
}

func (d *hostCountDriver) Open(name string) (driver.Conn, error) {
	conn, err := new(sqlite.Driver).Open(name)
	if err != nil {
		return nil, err
	}
	return &hostCountConn{Conn: conn, count: d.count}, nil
}
func (d *hostCountDriver) Connect(context.Context) (driver.Conn, error) { return d.Open(d.dsn) }
func (d *hostCountDriver) Driver() driver.Driver                        { return d }

type hostCountConn struct {
	driver.Conn
	count int64
}

func (c *hostCountConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	result, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	if err == nil && strings.HasPrefix(query, "DELETE FROM resource_index ") {
		return driver.RowsAffected(c.count), nil
	}
	return result, err
}

func TestHostRemoveExactCounterMCP(t *testing.T) {
	for _, count := range []int64{9007199254740993, math.MaxInt64} {
		t.Run(strconv.FormatInt(count, 10), func(t *testing.T) {
			ctx, session, db := toolSession(t, func(server *mcp.Server, db *sql.DB) {
				path := filepath.ToSlash(filepath.Join(os.Getenv("ZCODE_PLUGIN_DATA"), "state.sqlite3"))
				if !strings.HasPrefix(path, "/") {
					path = "/" + path
				}
				dsn := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{"_pragma": {"foreign_keys(1)"}}.Encode()}
				countingDB := sql.OpenDB(&hostCountDriver{dsn: dsn.String(), count: count})
				countingDB.SetMaxOpenConns(1)
				t.Cleanup(func() { countingDB.Close() })
				RegisterHostRemove(server, countingDB)
			})
			project, err := localdb.CreateProject(ctx, db, "Counter")
			if err != nil {
				t.Fatal(err)
			}
			host, err := localdb.AddHost(ctx, db, "large", "https://example.test/__zeta/api", project.ID)
			if err != nil {
				t.Fatal(err)
			}
			seedIndex(t, ctx, db, host.ID, localdb.IndexPut{Area: "responses", Path: "entry", Kind: "file"})
			output := hostRemoveResult(t, call(t, ctx, session, "host_remove", map[string]any{"alias": "large", "purgeLocal": true}))
			if output.RemovedHosts != 1 || output.RemovedIndexEntries != count || output.CurrentHostCleared {
				t.Fatalf("counter rounded: %+v", output)
			}
			remaining, err := localdb.ListHosts(ctx, db)
			if err != nil || len(remaining) != 0 {
				t.Fatal("wrapped driver did not execute the real removal")
			}
		})
	}
}
