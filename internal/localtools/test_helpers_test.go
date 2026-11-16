package localtools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"zeta-assistant/internal/config"
)

func configToolSession(t *testing.T, register func(*mcp.Server, *config.Store)) (context.Context, *mcp.ClientSession, *config.Store) {
	t.Helper()
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	store, err := config.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	server := mcp.NewServer(&mcp.Implementation{Name: "config-test", Version: "1"}, nil)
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

func breakConfig(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(os.Getenv("ZCODE_PLUGIN_DATA"), "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func checkLocalError(t *testing.T, result *mcp.CallToolResult) {
	t.Helper()
	if !result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
		t.Fatalf("expected local error: %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok || strings.TrimSpace(text.Text) == "" {
		t.Fatalf("missing useful error: %+v", result)
	}
}
