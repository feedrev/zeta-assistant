package remotetools

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"zeta-assistant/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func toolSession(t *testing.T, register func(*mcp.Server, *config.Store)) (context.Context, *mcp.ClientSession, *config.Store) {
	t.Helper()
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	store, err := config.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	server := mcp.NewServer(&mcp.Implementation{Name: "host-test", Version: "1"}, nil)
	register(server, store)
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
	return ctx, session, store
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

func addFixtureHost(ctx context.Context, store *config.Store, alias, baseURL string) (config.HostInfo, error) {
	project, err := store.CreateProject(ctx, "fixture "+alias)
	if err != nil {
		return config.HostInfo{}, err
	}
	return store.AddHost(ctx, alias, baseURL, project.ID)
}

func readConfig(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(os.Getenv("ZCODE_PLUGIN_DATA"), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func breakConfig(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(os.Getenv("ZCODE_PLUGIN_DATA"), "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
}
