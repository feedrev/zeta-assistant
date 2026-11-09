package live

import (
	"context"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"

	"zeta-assistant/internal/testsupport"

	"github.com/google/jsonschema-go/jsonschema"
)

func startLiveMCP(t *testing.T, ctx context.Context, toolNames ...string) (
	func(string, map[string]any, bool) map[string]any, func(),
) {
	t.Helper()
	binary := testsupport.StdioTestBinary(t, ctx)
	session, closeSession := testsupport.StartStdioSession(t, ctx, binary, t.TempDir())
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	inputs, outputs := map[string]*jsonschema.Resolved{}, map[string]*jsonschema.Resolved{}
	for _, tool := range listed.Tools {
		inputs[tool.Name] = testsupport.ResolveStdioSchema(t, tool.InputSchema)
		outputs[tool.Name] = testsupport.ResolveStdioSchema(t, tool.OutputSchema)
	}
	for _, name := range toolNames {
		if inputs[name] == nil || outputs[name] == nil {
			t.Fatalf("missing MCP tool %s", name)
		}
	}
	return testsupport.StdioToolCaller(t, ctx, session, inputs, outputs), closeSession
}

func liveZetaBaseURL(t *testing.T) string {
	t.Helper()
	raw := os.Getenv("ZETA_LIVE_URL")
	if raw == "" {
		raw = "http://127.0.0.1:18083"
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("invalid ZETA_LIVE_URL: %v", err)
	}
	ip := net.ParseIP(parsed.Hostname())
	if parsed.Scheme != "http" || ip == nil || !ip.IsLoopback() ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || parsed.RawPath != "" ||
		(parsed.Path != "" && parsed.Path != "/") {
		t.Fatal("ZETA_LIVE_URL must be an HTTP server root on a literal loopback IP, for example http://127.0.0.1:18083")
	}
	return strings.TrimSuffix(parsed.String(), "/")
}
