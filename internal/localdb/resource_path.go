package localdb

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

func validateResourceArea(area string) error {
	if area != "scenarios" && area != "responses" {
		return fmt.Errorf("%w: area must be scenarios or responses", ErrInvalidArgument)
	}
	return nil
}

func validateResourcePath(path string) error {
	if !utf8.ValidString(path) || strings.IndexByte(path, 0) >= 0 {
		return fmt.Errorf("%w: path must be valid Unicode without NUL", ErrInvalidArgument)
	}
	// Проверяем ключи дерева, а не ObjectPath: реальные имена могут содержать пробелы,
	// управляющие символы, обратные слеши и текст, похожий на диск.
	// Фиксированного ограничения длины и нормализации нет.
	for _, component := range strings.Split(path, "/") {
		if component == "" || component == "." || component == ".." {
			return fmt.Errorf("%w: path must have non-empty slash components other than . and ..", ErrInvalidArgument)
		}
	}
	return nil
}
