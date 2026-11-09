package localtools

import (
	"embed"
	"encoding/json"
	"fmt"
)

//go:embed schemas/*.json
var embeddedSchemas embed.FS

// Схемы встроены в программу: отсутствующий или некорректный JSON — ошибка контракта.
// Прерываем регистрацию вместо публикации сломанного инструмента.
// Каждый вызов читает свои байты без общего изменяемого состояния схем.
func mustLoadSchema(name string) json.RawMessage {
	raw, err := embeddedSchemas.ReadFile("schemas/" + name)
	if err != nil {
		panic(fmt.Errorf("read embedded MCP schema %q: %w", name, err))
	}
	if !json.Valid(raw) {
		panic(fmt.Errorf("invalid JSON in embedded MCP schema %q", name))
	}
	return json.RawMessage(raw)
}
