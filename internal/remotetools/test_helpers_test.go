package remotetools

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"zeta-assistant/internal/localdb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func toolSession(t *testing.T, register func(*mcp.Server, *sql.DB)) (context.Context, *mcp.ClientSession, *sql.DB) {
	t.Helper()
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	db, err := localdb.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	server := mcp.NewServer(&mcp.Implementation{Name: "host-test", Version: "1"}, nil)
	register(server, db)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return ctx, session, db
}

func call(t *testing.T, ctx context.Context, session *mcp.ClientSession, name string, arguments map[string]any) *mcp.CallToolResult {
	t.Helper()
	if arguments == nil {
		arguments = map[string]any{}
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("%s protocol error: %v", name, err)
	}
	return result
}

func addFixtureHost(ctx context.Context, db *sql.DB, alias, baseURL string) (localdb.Host, error) {
	project, err := localdb.CreateProject(ctx, db, "fixture "+alias)
	if err != nil {
		return localdb.Host{}, err
	}
	return localdb.AddHost(ctx, db, alias, baseURL, project.ID)
}
