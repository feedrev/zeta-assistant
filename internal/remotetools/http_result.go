package remotetools

import (
	"encoding/json"
	"net/http"

	"zeta-assistant/internal/api"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type apiEnvelope struct {
	Host         *string           `json:"host"`
	HTTPStatus   *int              `json:"httpStatus"`
	Outcome      string            `json:"outcome"`
	Data         json.RawMessage   `json:"data"`
	AdapterError *api.AdapterError `json:"adapterError,omitempty"`
}

func apiResult(envelope apiEnvelope) (*mcp.CallToolResult, error) {
	// Поля содержат строки, целые числа или уже проверенный исходный JSON.
	data, err := json.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{
		IsError:           envelope.Outcome != "success" || envelope.AdapterError != nil,
		StructuredContent: json.RawMessage(data),
		Content:           []mcp.Content{&mcp.TextContent{Text: string(data)}},
	}, nil
}

func apiReadResult(alias string, response api.Response, adapterError *api.AdapterError) (*mcp.CallToolResult, error) {
	envelope := apiEnvelope{Host: &alias, Outcome: "error", Data: response.Data, AdapterError: adapterError}
	if response.Status != 0 {
		envelope.HTTPStatus = &response.Status
	}
	if response.Status == http.StatusOK && adapterError == nil {
		envelope.Outcome = "success"
	}
	return apiResult(envelope)
}

// apiMutationResult различает отказ API и неоднозначную отправку.
// Даже документированная ошибка API может описывать изменения файловой системы.
func apiMutationResult(alias string, response api.Response, adapterError *api.AdapterError, successStatus int) (*mcp.CallToolResult, error) {
	envelope := apiEnvelope{Host: &alias, Outcome: "error", Data: response.Data, AdapterError: adapterError}
	if response.Status != 0 {
		envelope.HTTPStatus = &response.Status
	}
	if adapterError != nil && response.MutationAttempted {
		envelope.Outcome = "unknown"
	} else if adapterError == nil && response.Status == successStatus {
		envelope.Outcome = "success"
	}
	return apiResult(envelope)
}
