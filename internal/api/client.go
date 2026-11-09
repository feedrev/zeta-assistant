// Package api выполняет фиксированные HTTP-операции Zeta.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	HTTPTimeout  = 30 * time.Second
	MaxBodyBytes = 16 << 20
)

// AdapterError описывает локальный сбой; ошибки API остаются в Response.Data.
type AdapterError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *AdapterError) Error() string { return e.Code + ": " + e.Message }

type Response struct {
	Status int
	Data   json.RawMessage
	// MutationAttempted отмечает вход в Client.Do для мутации.
	// Это признак возможной отправки, а не подтверждение получения сервером.
	// Для GET остаётся false.
	MutationAttempted bool
}

type Client struct {
	httpClient http.Client
}

func NewClient() *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Новые соединения HTTP/1 исключают скрытые повторы GET в net/http
	// на повторно используемых соединениях и повторы потоков HTTP/2.
	transport.DisableKeepAlives = true
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	return &Client{httpClient: http.Client{
		Transport: transport,
		Timeout:   HTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

func (c *Client) Close() { c.httpClient.CloseIdleConnections() }

// getJSON буферизует JSON-объекты фиксированных GET без проверки предметных полей.
func (c *Client) getJSON(ctx context.Context, baseURL, endpoint string, additionalErrorStatuses ...int) (Response, *AdapterError) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(baseURL, "/")+endpoint, nil)
	if err != nil {
		return Response{}, &AdapterError{Code: "HTTP_TRANSPORT_ERROR", Message: err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	response, err := c.httpClient.Do(req)
	if err != nil {
		return Response{}, transportError(err)
	}
	return readJSONResponse(response, http.MethodGet, endpoint, http.StatusOK, additionalErrorStatuses...)
}

// mutateJSON отправляет одну мутацию с фиксированными методом, адресом и статусами.
// При body=nil не отправляются тело и Content-Type.
// Ошибки подготовки локальны; вход в Do означает возможную отправку.
func (c *Client) mutateJSON(ctx context.Context, baseURL, method, endpoint string, body any, successStatus int, additionalErrorStatuses ...int) (Response, *AdapterError) {
	var requestBody io.Reader
	if body != nil {
		encodedBody, err := json.Marshal(body)
		if err != nil {
			return Response{}, &AdapterError{Code: "INVALID_ARGUMENT", Message: err.Error()}
		}
		requestBody = bytes.NewReader(encodedBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(baseURL, "/")+endpoint, requestBody)
	if err != nil {
		return Response{}, &AdapterError{Code: "HTTP_TRANSPORT_ERROR", Message: err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Zeta-Request", "1")
	if err := ctx.Err(); err != nil {
		return Response{}, transportError(err)
	}
	response, err := c.httpClient.Do(req)
	if err != nil {
		return Response{MutationAttempted: true}, transportError(err)
	}
	result, adapterError := readJSONResponse(response, method, endpoint, successStatus, additionalErrorStatuses...)
	result.MutationAttempted = true
	return result, adapterError
}

// readJSONResponse буферизует ответ без проверки предметных полей.
func readJSONResponse(response *http.Response, method, endpoint string, successStatus int, additionalErrorStatuses ...int) (Response, *AdapterError) {
	defer response.Body.Close()
	result := Response{Status: response.StatusCode}
	if response.ContentLength > MaxBodyBytes {
		return result, bodyTooLarge()
	}
	// Лимит действует и после автоматической распаковки gzip в net/http.
	body, err := io.ReadAll(io.LimitReader(response.Body, MaxBodyBytes+1))
	if len(body) > MaxBodyBytes {
		return result, bodyTooLarge()
	}
	if err != nil {
		return result, transportError(err)
	}

	// Успех без JSON допустим только для операций, явно ожидающих 204.
	if successStatus == http.StatusNoContent && response.StatusCode == successStatus {
		if len(body) != 0 {
			return result, &AdapterError{Code: "INVALID_HTTP_RESPONSE", Message: "Expected no response body"}
		}
		return result, nil
	}

	var object map[string]json.RawMessage
	validObject := utf8.Valid(body) && json.Unmarshal(body, &object) == nil && object != nil
	if validObject {
		var compact bytes.Buffer
		if err := json.Compact(&compact, body); err != nil {
			return result, &AdapterError{Code: "INVALID_HTTP_RESPONSE", Message: "Invalid JSON response"}
		}
		result.Data = compact.Bytes()
	}
	switch {
	case response.StatusCode == successStatus:
		if !validObject {
			return result, &AdapterError{Code: "INVALID_HTTP_RESPONSE", Message: "Expected a valid JSON object response"}
		}
	case expectedAPIErrorStatus(response.StatusCode, additionalErrorStatuses):
		if !validObject || !validAPIError(result.Data) {
			return result, &AdapterError{Code: "INVALID_HTTP_RESPONSE", Message: "Expected an API error object"}
		}
	default:
		return result, &AdapterError{Code: "UNEXPECTED_HTTP_STATUS", Message: "Unexpected HTTP status for " + method + " " + endpoint}
	}
	return result, nil
}

// Дополнительные статусы задаёт фиксированная операция, а не входные данные MCP.
func expectedAPIErrorStatus(status int, additional []int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError:
		return true
	default:
		return slices.Contains(additional, status)
	}
}

func bodyTooLarge() *AdapterError {
	return &AdapterError{Code: "RESPONSE_TOO_LARGE", Message: "HTTP response body exceeds 16 MiB"}
}

func transportError(err error) *AdapterError {
	code := "HTTP_TRANSPORT_ERROR"
	var networkError net.Error
	switch {
	case errors.Is(err, context.Canceled):
		code = "HTTP_CANCELED"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &networkError) && networkError.Timeout():
		code = "HTTP_TIMEOUT"
	}
	return &AdapterError{Code: code, Message: err.Error()}
}

func validAPIError(data json.RawMessage) bool {
	var payload struct {
		Error *struct {
			Code    *string `json:"code"`
			Message *string `json:"message"`
		} `json:"error"`
	}
	return json.Unmarshal(data, &payload) == nil && payload.Error != nil &&
		payload.Error.Code != nil && payload.Error.Message != nil
}
