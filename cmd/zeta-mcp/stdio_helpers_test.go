package main

import (
	"context"
	"testing"

	"zeta-assistant/internal/testsupport"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func stdioTestBinary(t *testing.T, ctx context.Context) string {
	t.Helper()
	return testsupport.StdioTestBinary(t, ctx)
}

func startStdioSession(t *testing.T, ctx context.Context, binary, dataDir string) (*mcp.ClientSession, func()) {
	t.Helper()
	return testsupport.StartStdioSession(t, ctx, binary, dataDir)
}

func stdioToolCaller(t *testing.T, ctx context.Context, session *mcp.ClientSession,
	inputs, outputs map[string]*jsonschema.Resolved,
) func(string, map[string]any, bool) map[string]any {
	t.Helper()
	return testsupport.StdioToolCaller(t, ctx, session, inputs, outputs)
}

func resolveStdioSchema(t *testing.T, value any) *jsonschema.Resolved {
	t.Helper()
	return testsupport.ResolveStdioSchema(t, value)
}
