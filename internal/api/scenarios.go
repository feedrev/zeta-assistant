package api

import (
	"context"
	"net/http"
)

// ListScenarios передаёт JSON-объект API без проверки полей.
// Использует уже выбранный базовый URL API и не обращается к localdb.
func (c *Client) ListScenarios(ctx context.Context, baseURL string) (Response, *AdapterError) {
	return c.getJSON(ctx, baseURL, "/scenarios")
}

// ActivateScenario запрашивает замену runtime одним фиксированным запросом.
// Остановку, очистку журнала, установку mappings и очистку выполняет API.
func (c *Client) ActivateScenario(ctx context.Context, baseURL, path string) (Response, *AdapterError) {
	return c.mutateJSON(ctx, baseURL, http.MethodPost, "/scenarios/activate", map[string]string{
		"path": path,
	}, http.StatusOK, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity)
}

// StopScenario запрашивает остановку или повторную очистку runtime одним запросом.
// API сохраняет файлы workspace и журнал запросов.
func (c *Client) StopScenario(ctx context.Context, baseURL string) (Response, *AdapterError) {
	response, adapterError := c.mutateJSON(ctx, baseURL, http.MethodPost, "/scenarios/stop", nil, http.StatusOK)
	// Общий обработчик мутаций допускает 404 для существующих файловых операций.
	// Для остановки документированы только 400/403/500;
	// 404 остаётся неоднозначным результатом мутации.
	if response.Status == http.StatusNotFound && adapterError == nil {
		adapterError = &AdapterError{Code: "UNEXPECTED_HTTP_STATUS", Message: "Unexpected HTTP status for POST /scenarios/stop"}
	}
	return response, adapterError
}
