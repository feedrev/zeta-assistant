package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const MaxMessageBytes = 16 << 20

// StdioTransport проверяет размер сериализованного сообщения с ID,
// экранированием, текстовой копией, пакетами и переводом строки.
// Обработчики инструментов не получают ID.
func StdioTransport() *mcp.IOTransport {
	return &mcp.IOTransport{Reader: os.Stdin, Writer: &messageSizeWriter{output: os.Stdout}}
}

type messageSizeWriter struct {
	output io.Writer
}

// Как и StdioTransport из SDK, при закрытии сессии не закрываем stdout процесса.
func (w *messageSizeWriter) Close() error { return nil }

func (w *messageSizeWriter) Write(frame []byte) (int, error) {
	bounded, err := boundedFrame(frame)
	if err != nil {
		return 0, err
	}
	n, err := w.output.Write(bounded)
	if err != nil {
		return 0, err
	}
	if n != len(bounded) {
		return 0, io.ErrShortWrite
	}
	// Для SDK обработано всё исходное сообщение, даже если оно заменено короткой ошибкой.
	return len(frame), nil
}

func boundedFrame(frame []byte) ([]byte, error) {
	if len(frame) <= MaxMessageBytes {
		return frame, nil
	}
	trimmed := bytes.TrimSpace(frame)
	batch := len(trimmed) > 0 && trimmed[0] == '['
	messages := []json.RawMessage{trimmed}
	if batch {
		if err := json.Unmarshal(trimmed, &messages); err != nil {
			return nil, err
		}
	}
	changed := false
	for i, raw := range messages {
		message, err := jsonrpc.DecodeMessage(raw)
		if err != nil {
			return nil, err
		}
		response, ok := message.(*jsonrpc.Response)
		if !ok {
			continue
		}
		// Поиск по индексу возвращает локальный результат без HTTP-обёртки.
		// При превышении размера сохраняем обычный формат локальной ошибки.
		var indexResult struct {
			Page *struct {
				Host    json.RawMessage `json:"host"`
				Entries json.RawMessage `json:"entries"`
			} `json:"structuredContent"`
		}
		var failure *mcp.CallToolResult
		if err := json.Unmarshal(response.Result, &indexResult); err == nil &&
			indexResult.Page != nil && indexResult.Page.Entries != nil &&
			bytes.HasPrefix(bytes.TrimSpace(indexResult.Page.Host), []byte("{")) {
			failure = &mcp.CallToolResult{}
			failure.SetError(fmt.Errorf("Serialized MCP message exceeds 16 MiB; reduce limit"))
		} else {
			// Читаем только заголовок обёртки, не декодируя и не пересобирая данные API.
			var result struct {
				Envelope *struct {
					Host    *string `json:"host"`
					Status  *int    `json:"httpStatus"`
					Outcome string  `json:"outcome"`
				} `json:"structuredContent"`
			}
			if err := json.Unmarshal(response.Result, &result); err != nil ||
				result.Envelope == nil || result.Envelope.Outcome == "" {
				continue
			}
			hostJSON, err := json.Marshal(result.Envelope.Host)
			if err != nil {
				return nil, err
			}
			statusJSON, err := json.Marshal(result.Envelope.Status)
			if err != nil {
				return nil, err
			}
			// Здесь есть ID и результаты, но нет имени инструмента и его аннотаций,
			// поэтому чтение нельзя отличить от мутации. При потере полного результата
			// выставляем unknown даже вместо успеха или частичного сбоя.
			// Сохраняем только известные host и httpStatus, не восстанавливая поля данных.
			// Порядок байтов обёртки и текстовой копии должен совпадать.
			envelope := json.RawMessage(fmt.Sprintf(
				`{"host":%s,"httpStatus":%s,"outcome":"unknown","data":null,"adapterError":{"code":"RESPONSE_TOO_LARGE","message":"Serialized MCP message exceeds 16 MiB"}}`,
				hostJSON, statusJSON,
			))
			failure = &mcp.CallToolResult{
				IsError:           true,
				StructuredContent: envelope,
				Content:           []mcp.Content{&mcp.TextContent{Text: string(envelope)}},
			}
		}
		// Заменяем только result. Сохраняем ID как исходный JSON:
		// разбор целого ID через float64 в SDK может округлить большие значения.
		var replacement map[string]json.RawMessage
		if err := json.Unmarshal(raw, &replacement); err != nil {
			return nil, err
		}
		replacement["result"], err = json.Marshal(failure)
		if err != nil {
			return nil, err
		}
		messages[i], err = json.Marshal(replacement)
		if err != nil {
			return nil, err
		}
		changed = true
	}
	if !changed {
		return nil, fmt.Errorf("outgoing MCP frame exceeds 16 MiB")
	}
	encoded := []byte(messages[0])
	if batch {
		var err error
		encoded, err = json.Marshal(messages)
		if err != nil {
			return nil, err
		}
	}
	encoded = append(encoded, '\n')
	if len(encoded) > MaxMessageBytes {
		// Переданные клиентом ID и alias могут не оставить места даже для короткой ошибки.
		return nil, fmt.Errorf("MCP response identifiers/envelopes exceed 16 MiB")
	}
	return encoded, nil
}
