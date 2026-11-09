package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// ClearJournal удаляет только явно выбранную историческую часть журнала.
// Query-параметры кодируются один раз; сценарий, runtime и файловая система не проверяются.
func (c *Client) ClearJournal(ctx context.Context, baseURL string, scenario *string, noScenario bool) (Response, *AdapterError) {
	if (scenario != nil) == noScenario || scenario != nil && *scenario == "" {
		return Response{}, &AdapterError{Code: "INVALID_ARGUMENT", Message: "Exactly one of a non-empty scenario or noScenario=true is required"}
	}
	query := url.Values{}
	if scenario != nil {
		query.Set("scenario", *scenario)
	} else {
		query.Set("noScenario", "true")
	}
	response, adapterError := c.mutateJSON(ctx, baseURL, http.MethodDelete, "/requests?"+query.Encode(), nil, http.StatusNoContent)
	// Общий обработчик допускает 404 для существующих файловых операций.
	// Для очистки журнала документированы только 400/403/500,
	// поэтому 404 остаётся неоднозначным результатом мутации.
	if response.Status == http.StatusNotFound && adapterError == nil {
		adapterError = &AdapterError{Code: "UNEXPECTED_HTTP_STATUS", Message: "Unexpected HTTP status for DELETE /requests"}
	}
	return response, adapterError
}

// JournalListOptions содержит только документированные query-параметры журнала.
// Указатель nil исключает параметр; явные unmatched=false и offset=0 сохраняются.
type JournalListOptions struct {
	Scenario   *string
	NoScenario bool
	Unmatched  *bool
	Limit      *int
	Offset     *int
}

// ListJournal читает одну страницу сводок без перехода по hasMore и загрузки деталей.
// Значения по умолчанию для отсутствующих параметров определяет Zeta.
func (c *Client) ListJournal(ctx context.Context, baseURL string, options JournalListOptions) (Response, *AdapterError) {
	query := url.Values{}
	if options.Scenario != nil {
		query.Set("scenario", *options.Scenario)
	}
	if options.NoScenario {
		query.Set("noScenario", "true")
	}
	if options.Unmatched != nil {
		query.Set("unmatched", strconv.FormatBool(*options.Unmatched))
	}
	if options.Limit != nil {
		query.Set("limit", strconv.Itoa(*options.Limit))
	}
	if options.Offset != nil {
		query.Set("offset", strconv.Itoa(*options.Offset))
	}
	endpoint := "/requests"
	if len(query) != 0 {
		endpoint += "?" + query.Encode()
	}
	response, adapterError := c.getJSON(ctx, baseURL, endpoint)
	// Общий обработчик допускает 404 для существующих операций.
	// Для списка журнала документированы только 400/403/500;
	// неожиданные статусы остаются ошибками чтения.
	if response.Status == http.StatusNotFound && adapterError == nil {
		adapterError = &AdapterError{Code: "UNEXPECTED_HTTP_STATUS", Message: "Unexpected HTTP status for GET /requests"}
	}
	return response, adapterError
}

// GetJournal читает подробности события по UUID без запроса списка
// и интерпретации исторических mappings и очищенных сервером данных запроса.
func (c *Client) GetJournal(ctx context.Context, baseURL, id string) (Response, *AdapterError) {
	return c.getJSON(ctx, baseURL, "/requests/"+url.PathEscape(id))
}
