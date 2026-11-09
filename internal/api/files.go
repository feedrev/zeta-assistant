package api

import (
	"context"
	"net/http"
	"net/url"
)

func (c *Client) ScenarioFilesTree(ctx context.Context, baseURL string) (Response, *AdapterError) {
	return c.getJSON(ctx, baseURL, "/files/scenarios")
}

func (c *Client) ResponseFilesTree(ctx context.Context, baseURL string) (Response, *AdapterError) {
	return c.getJSON(ctx, baseURL, "/files/responses")
}

// ReadFile читает фиксированный адрес содержимого. Путь кодируется один раз
// как query-параметр без декодирования, нормализации и трактовки как пути URL.
func (c *Client) ReadFile(ctx context.Context, baseURL, area, path string) (Response, *AdapterError) {
	var endpoint string
	switch area {
	case "scenarios":
		endpoint = "/files/scenarios/content"
	case "responses":
		endpoint = "/files/responses/content"
	default:
		return Response{}, &AdapterError{Code: "INVALID_ARGUMENT", Message: "area must be scenarios or responses"}
	}
	query := url.Values{"path": {path}}
	return c.getJSON(ctx, baseURL, endpoint+"?"+query.Encode(), http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType)
}

// WriteResponseFile перезаписывает существующий общий файл ответа.
// После входа в Do любая ошибка считается неоднозначным результатом,
// если не удалось прочитать ошибку API.
func (c *Client) WriteResponseFile(ctx context.Context, baseURL, path, content string) (Response, *AdapterError) {
	return c.mutateJSON(ctx, baseURL, http.MethodPut, "/files/responses/content", map[string]string{
		"path": path, "content": content,
	}, http.StatusOK, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType)
}

// WriteScenarioFile перезаписывает существующий файл сценария.
// После входа в Do любая ошибка считается неоднозначным результатом,
// если не удалось прочитать ошибку API.
func (c *Client) WriteScenarioFile(ctx context.Context, baseURL, path, content string) (Response, *AdapterError) {
	return c.mutateJSON(ctx, baseURL, http.MethodPut, "/files/scenarios/content", map[string]string{
		"path": path, "content": content,
	}, http.StatusOK, http.StatusConflict, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity)
}

// CreateObject создаёт один явно выбранный пустой объект в фиксированной области.
// Создание родительских директорий и запись содержимого — отдельные операции.
func (c *Client) CreateObject(ctx context.Context, baseURL, area, path, objectType string) (Response, *AdapterError) {
	var endpoint string
	switch area {
	case "scenarios":
		endpoint = "/files/scenarios"
	case "responses":
		endpoint = "/files/responses"
	default:
		return Response{}, &AdapterError{Code: "INVALID_ARGUMENT", Message: "area must be scenarios or responses"}
	}
	return c.mutateJSON(ctx, baseURL, http.MethodPost, endpoint, map[string]string{
		"path": path, "type": objectType,
	}, http.StatusCreated, http.StatusConflict)
}

// RenameObject переименовывает объект в той же родительской директории.
// Итоговый путь вычисляет сервер; клиент не пересобирает имена.
func (c *Client) RenameObject(ctx context.Context, baseURL, area, path, newName string) (Response, *AdapterError) {
	switch area {
	case "scenarios":
		return c.mutateJSON(ctx, baseURL, http.MethodPatch, "/files/scenarios", map[string]string{
			"path": path, "newName": newName,
		}, http.StatusOK, http.StatusConflict, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity)
	case "responses":
		return c.mutateJSON(ctx, baseURL, http.MethodPatch, "/files/responses", map[string]string{
			"path": path, "newName": newName,
		}, http.StatusOK, http.StatusConflict)
	default:
		return Response{}, &AdapterError{Code: "INVALID_ARGUMENT", Message: "area must be scenarios or responses"}
	}
}

// DeleteObject удаляет объект или поддерево в фиксированной области.
// Путь кодируется один раз как query-параметр без декодирования и нормализации.
func (c *Client) DeleteObject(ctx context.Context, baseURL, area, path string) (Response, *AdapterError) {
	var endpoint string
	switch area {
	case "scenarios":
		endpoint = "/files/scenarios"
	case "responses":
		endpoint = "/files/responses"
	default:
		return Response{}, &AdapterError{Code: "INVALID_ARGUMENT", Message: "area must be scenarios or responses"}
	}
	query := url.Values{"path": {path}}
	return c.mutateJSON(ctx, baseURL, http.MethodDelete, endpoint+"?"+query.Encode(), nil, http.StatusNoContent)
}
