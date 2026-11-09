package testsupport

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func StdioTestBinary(t *testing.T, ctx context.Context) string {
	t.Helper()
	binary := os.Getenv("ZETA_STDIO_TEST_BINARY")
	if binary == "" {
		suffix := ""
		if runtime.GOOS == "windows" {
			suffix = ".exe"
		}
		binary = filepath.Join(t.TempDir(), "zeta-mcp"+suffix)
		goBinary := filepath.Join(runtime.GOROOT(), "bin", "go"+suffix)
		build := exec.CommandContext(ctx, goBinary, "build", "-o", binary, "zeta-assistant/cmd/zeta-mcp")
		build.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0")
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("offline stdio binary build: %v\n%s", err, output)
		}
	}
	return binary
}

func StartStdioSession(t *testing.T, ctx context.Context, binary, dataDir string) (*mcp.ClientSession, func()) {
	t.Helper()
	var stderr bytes.Buffer
	command := exec.CommandContext(ctx, binary)
	command.Env = append(os.Environ(), "ZCODE_PLUGIN_DATA="+dataDir)
	command.Stderr = &stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "stdio-regression", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatalf("stdio initialize: %v", err)
	}
	closed := false
	closeSession := func() {
		t.Helper()
		if closed {
			return
		}
		closed = true
		err := session.Close()
		if err != nil || command.ProcessState == nil || command.ProcessState.ExitCode() != 0 || stderr.Len() != 0 {
			t.Errorf("unclean stdio shutdown: error=%v state=%v stderr=%q", err, command.ProcessState, stderr.String())
		}
	}
	t.Cleanup(closeSession)
	return session, closeSession
}

func StdioToolCaller(t *testing.T, ctx context.Context, session *mcp.ClientSession,
	inputs, outputs map[string]*jsonschema.Resolved,
) func(string, map[string]any, bool) map[string]any {
	t.Helper()
	return func(name string, arguments map[string]any, wantError bool) map[string]any {
		t.Helper()
		if arguments == nil {
			arguments = map[string]any{}
		}
		if !wantError {
			if err := inputs[name].Validate(arguments); err != nil {
				t.Fatalf("%s input schema: %v", name, err)
			}
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
		if err != nil {
			t.Fatalf("%s protocol error: %v", name, err)
		}
		if result.IsError != wantError {
			t.Fatalf("%s isError=%v, want %v: %+v", name, result.IsError, wantError, result)
		}
		if err := outputs[name].Validate(result.StructuredContent); err != nil {
			t.Fatalf("%s output schema: %v", name, err)
		}
		value, ok := result.StructuredContent.(map[string]any)
		if !ok || len(result.Content) != 1 {
			t.Fatalf("%s missing structured/text output: %+v", name, result)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatalf("%s fallback type=%T", name, result.Content[0])
		}
		var fallback any
		if err := json.Unmarshal([]byte(text.Text), &fallback); err != nil || !reflect.DeepEqual(value, fallback) {
			t.Fatalf("%s fallback differs: %v", name, err)
		}
		return value
	}
}

func ResolveStdioSchema(t *testing.T, value any) *jsonschema.Resolved {
	t.Helper()
	if value == nil {
		t.Fatal("missing published schema")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatalf("invalid published schema: %v", err)
	}
	return resolved
}
