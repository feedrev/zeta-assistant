package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func scenarioData(value string) json.RawMessage {
	return json.RawMessage(`{"scenarios":["` + value + `"],"activeScenario":null,"installedMappings":[],"cleanupRequired":true}`)
}

func apiFrame(t *testing.T, id string, data json.RawMessage) []byte {
	t.Helper()
	envelope := json.RawMessage(`{"host":"qa","httpStatus":200,"outcome":"success","data":` + string(data) + `}`)
	return envelopeFrame(t, id, envelope, false)
}

func envelopeFrame(t *testing.T, id any, envelope json.RawMessage, isError bool) []byte {
	t.Helper()
	result := &mcp.CallToolResult{
		IsError:           isError,
		StructuredContent: envelope,
		Content:           []mcp.Content{&mcp.TextContent{Text: string(envelope)}},
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	// Собираем сообщение напрямую, чтобы проверить ID вне точности
	// MakeID(float64) из SDK, а также нулевые и отрицательные ID.
	frame, err := json.Marshal(struct {
		Version string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Result  json.RawMessage `json:"result"`
	}{Version: "2.0", ID: id, Result: raw})
	if err != nil {
		t.Fatal(err)
	}
	return append(frame, '\n')
}

func checkFrameSizeUnknown(t *testing.T, frame []byte, id any, host *string, status *int) {
	t.Helper()
	if len(frame) > MaxMessageBytes {
		t.Fatalf("oversized frame escaped the guard: %d", len(frame))
	}
	message, err := jsonrpc.DecodeMessage(bytes.TrimSpace(frame))
	if err != nil {
		t.Fatal(err)
	}
	response, ok := message.(*jsonrpc.Response)
	if !ok {
		t.Fatalf("not a JSON-RPC response: %+v", message)
	}
	var header struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(frame, &header); err != nil {
		t.Fatal(err)
	}
	expectedID, err := json.Marshal(id)
	if err != nil || !bytes.Equal(header.ID, expectedID) {
		t.Fatalf("lost JSON-RPC response ID: %s; want %s: %v", header.ID, expectedID, err)
	}
	var result struct {
		IsError  bool `json:"isError"`
		Envelope struct {
			Host         *string         `json:"host"`
			HTTPStatus   *int            `json:"httpStatus"`
			Outcome      string          `json:"outcome"`
			Data         json.RawMessage `json:"data"`
			AdapterError *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"adapterError,omitempty"`
		} `json:"structuredContent"`
		Content []struct{ Type, Text string } `json:"content"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	envelope := result.Envelope
	if !result.IsError || envelope.Outcome != "unknown" || string(envelope.Data) != "null" ||
		envelope.AdapterError == nil || envelope.AdapterError.Code != "RESPONSE_TOO_LARGE" ||
		!reflect.DeepEqual(envelope.Host, host) || !reflect.DeepEqual(envelope.HTTPStatus, status) {
		t.Fatalf("size error lost envelope: %+v", result)
	}
	if len(result.Content) != 1 || result.Content[0].Type != "text" {
		t.Fatalf("size error lost fallback: %+v", result.Content)
	}
	raw, err := json.Marshal(envelope)
	if err != nil || string(raw) != result.Content[0].Text {
		t.Fatalf("size error fallback differs: %s, %v", raw, err)
	}
}

func TestMessageSizeIncludesIDAndEscaping(t *testing.T) {
	for _, tt := range []struct{ name, id, value string }{
		{"fallback", "request", strings.Repeat("x", 9<<20)},
		{"HTML escaping", "request", strings.Repeat("<", 2<<20)},
		{"ID overhead", strings.Repeat("i", 1<<20), strings.Repeat("x", (8<<20)-(1<<18))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := scenarioData(tt.value)
			if len(data) >= 16<<20 {
				t.Fatal("test must fit the HTTP body limit")
			}
			frame := apiFrame(t, tt.id, data)
			if len(frame) <= MaxMessageBytes {
				t.Fatalf("test frame is not oversized: %d", len(frame))
			}
			if tt.name == "ID overhead" && len(apiFrame(t, "", data)) >= MaxMessageBytes {
				t.Fatal("test must overflow only after including the actual ID")
			}
			var wire bytes.Buffer
			writer := messageSizeWriter{output: &wire}
			n, err := writer.Write(frame)
			if err != nil || n != len(frame) {
				t.Fatalf("write = %d, %v", n, err)
			}
			checkFrameSizeUnknown(t, wire.Bytes(), tt.id, new("qa"), new(200))
		})
	}
}

func TestMessageExactBoundary(t *testing.T) {
	empty := apiFrame(t, "", scenarioData(""))
	count := (MaxMessageBytes - len(empty)) / 2
	data := scenarioData(strings.Repeat("x", count))
	frame := apiFrame(t, "", data)
	id := strings.Repeat("i", MaxMessageBytes-len(frame))
	frame = apiFrame(t, id, data)
	if len(frame) != MaxMessageBytes {
		t.Fatalf("boundary frame = %d bytes", len(frame))
	}
	bounded, err := boundedFrame(frame)
	if err != nil || !bytes.Equal(bounded, frame) {
		t.Fatalf("exact boundary was changed/rejected: %v", err)
	}
	over := apiFrame(t, id+"x", data)
	if len(over) != MaxMessageBytes+1 {
		t.Fatalf("overflow frame = %d bytes", len(over))
	}
	bounded, err = boundedFrame(over)
	if err != nil {
		t.Fatal(err)
	}
	checkFrameSizeUnknown(t, bounded, id+"x", new("qa"), new(200))
}

func TestMessageBatchLimit(t *testing.T) {
	data := scenarioData(strings.Repeat("x", 3<<20))
	frames := []json.RawMessage{}
	for _, id := range []string{"first", "second", "third"} {
		frame := apiFrame(t, id, data)
		if len(frame) >= MaxMessageBytes {
			t.Fatal("each individual result must fit")
		}
		frames = append(frames, bytes.TrimSpace(frame))
	}
	batch, err := json.Marshal(frames)
	if err != nil {
		t.Fatal(err)
	}
	batch = append(batch, '\n')
	if len(batch) <= MaxMessageBytes {
		t.Fatal("batch must exceed the combined limit")
	}
	bounded, err := boundedFrame(batch)
	if err != nil {
		t.Fatal(err)
	}
	var replacements []json.RawMessage
	if err := json.Unmarshal(bounded, &replacements); err != nil {
		t.Fatal(err)
	}
	if len(replacements) != 3 {
		t.Fatalf("batch lost responses: %d", len(replacements))
	}
	for i, id := range []string{"first", "second", "third"} {
		checkFrameSizeUnknown(t, replacements[i], id, new("qa"), new(200))
	}
}

func TestMessageCannotSendOversizedIdentifier(t *testing.T) {
	frame := apiFrame(t, strings.Repeat("i", MaxMessageBytes), scenarioData(""))
	var wire bytes.Buffer
	writer := messageSizeWriter{output: &wire}
	if _, err := writer.Write(frame); err == nil || wire.Len() != 0 {
		t.Fatal("oversized ID caused an oversized/truncated response to be written")
	}
}

func TestMessagePreservesRawNumbers(t *testing.T) {
	data := json.RawMessage(`{"scenarios":[],"activeScenario":null,"installedMappings":[],"cleanupRequired":false,"number":9007199254740993,"optional":null}`)
	frame := apiFrame(t, "number-test", data)
	bounded, err := boundedFrame(frame)
	if err != nil || !bytes.Equal(frame, bounded) {
		t.Fatalf("small frame changed: %v", err)
	}
	if bytes.Count(frame, []byte("9007199254740993")) != 2 {
		t.Fatal("numeric precision was lost in structuredContent or fallback")
	}
}

func TestMessageMutationResultDeliveryIsUnknown(t *testing.T) {
	payload := strings.Repeat("x", 9<<20)
	for _, tt := range []struct {
		name    string
		id      any
		host    *string
		status  *int
		outcome string
		isError bool
		data    string
	}{
		{
			name: "reported success", id: int64(9007199254740993), host: new("qa"), status: new(200),
			outcome: "success", data: `{"saved":true,"mappingUpdated":true}`,
		},
		{
			name: "saved but runtime failed", id: "partial", host: new("хост<&\""), status: new(500),
			outcome: "error", isError: true,
			data: `{"saved":true,"path":"demo/mappings/a.json","error":{"code":"MAPPING_APPLY_FAILED","message":"failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true}}`,
		},
		{
			name: "saved false is not rollback", id: int64(0), host: new("qa"), status: new(400),
			outcome: "error", isError: true,
			data: `{"saved":false,"path":"demo/mappings/a.json","error":{"code":"INVALID_PATH","message":"failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true}}`,
		},
		{
			name: "original uncertainty", id: int64(-7), host: new("qa"),
			outcome: "unknown", isError: true, data: `{"saved":true,"future":null}`,
		},
		{
			name: "unknown host and status", id: "", outcome: "error", isError: true,
			data: `{"error":{"code":"LOCAL_ERROR","message":"failed"}}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var data map[string]any
			if err := json.Unmarshal([]byte(tt.data), &data); err != nil {
				t.Fatal(err)
			}
			makeFrame := func() []byte {
				t.Helper()
				envelope, err := json.Marshal(map[string]any{
					"host": tt.host, "httpStatus": tt.status, "outcome": tt.outcome, "data": data,
				})
				if err != nil {
					t.Fatal(err)
				}
				return envelopeFrame(t, tt.id, envelope, tt.isError)
			}
			original := makeFrame()
			unchanged, err := boundedFrame(original)
			if err != nil || !bytes.Equal(original, unchanged) {
				t.Fatalf("ordinary mutation result changed: %v", err)
			}
			// Искусственные данные вызывают переполнение сообщения.
			// Нельзя выводить итог операции из saved/state или структуры ответа API.
			data["payload"] = payload
			original = makeFrame()
			if len(original) <= MaxMessageBytes {
				t.Fatal("expected oversized mutation result")
			}
			var wire bytes.Buffer
			writer := messageSizeWriter{output: &wire}
			n, err := writer.Write(original)
			if err != nil || n != len(original) {
				t.Fatalf("replacement write = %d, %v", n, err)
			}
			checkFrameSizeUnknown(t, wire.Bytes(), tt.id, tt.host, tt.status)
		})
	}
}

func TestMessageSizeLocalResult(t *testing.T) {
	data, err := json.Marshal(map[string]any{
		"host":    map[string]any{"id": 1, "alias": "neutral"},
		"entries": []any{map[string]any{"text": strings.Repeat("<", 2<<20)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		id   any
	}{
		{"string ID", "local<&\""}, {"exact int64 ID", int64(9007199254740993)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			small := envelopeFrame(t, tt.id, json.RawMessage(`{"host":{"id":1},"entries":[]}`), false)
			var wire bytes.Buffer
			writer := messageSizeWriter{output: &wire}
			n, err := writer.Write(small)
			if err != nil || n != len(small) || !bytes.Equal(wire.Bytes(), small) {
				t.Fatalf("allowed local result changed: n=%d err=%v", n, err)
			}
			wire.Reset()
			frame := envelopeFrame(t, tt.id, data, false)
			if len(frame) <= MaxMessageBytes {
				t.Fatalf("fixture must exceed 16 MiB: %d", len(frame))
			}
			n, err = writer.Write(frame)
			if err != nil || n != len(frame) {
				t.Fatalf("replacement write: n=%d err=%v", n, err)
			}
			if wire.Len() > 1024 {
				t.Fatalf("size error was not bounded: %d bytes", wire.Len())
			}
			var response struct {
				ID     json.RawMessage `json:"id"`
				Result struct {
					IsError           bool                          `json:"isError"`
					StructuredContent json.RawMessage               `json:"structuredContent"`
					Content           []struct{ Type, Text string } `json:"content"`
				} `json:"result"`
			}
			if err := json.Unmarshal(wire.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			wantID, err := json.Marshal(tt.id)
			if err != nil || !bytes.Equal(response.ID, wantID) {
				t.Fatalf("response ID changed: got=%s want=%s err=%v", response.ID, wantID, err)
			}
			result := response.Result
			if !result.IsError || len(result.StructuredContent) != 0 || len(result.Content) != 1 || result.Content[0].Type != "text" || result.Content[0].Text != "Serialized MCP message exceeds 16 MiB; reduce limit" {
				t.Fatalf("local size error: %+v", result)
			}
		})
	}
}
