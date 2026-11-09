package localdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrKnowledgeNotFound = errors.New("knowledge not found")

const knowledgeEntryFields = "id, area, path, title, body, sources, updated_at"

// KnowledgeEntry принадлежит проекту; его контекст передаёт вызывающий код.
type KnowledgeEntry struct {
	ID        int64    `json:"id"`
	Area      *string  `json:"area"`
	Path      *string  `json:"path"`
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	Sources   []string `json:"sources"`
	UpdatedAt string   `json:"updatedAt"`
}

// KnowledgePut без ID создаёт запись, с ID полностью заменяет существующую.
// Area/Path со значением nil очищают привязку к ресурсу, в том числе при замене.
type KnowledgePut struct {
	ID      *int64
	Area    *string
	Path    *string
	Title   string
	Body    string
	Sources []string
}

// PutKnowledge использует только явный ID проекта, без настроек и HTTP.
func PutKnowledge(ctx context.Context, db *sql.DB, projectID int64, input KnowledgePut) (KnowledgeEntry, error) {
	if err := validateProjectID(projectID); err != nil {
		return KnowledgeEntry{}, err
	}
	if err := validateKnowledgePut(input); err != nil {
		return KnowledgeEntry{}, err
	}
	sources, err := json.Marshal(input.Sources)
	if err != nil {
		return KnowledgeEntry{}, fmt.Errorf("encode knowledge sources: %w", err)
	}
	now := time.Now().UTC().Format(utcMillisFormat)
	row := writeKnowledgeRow(ctx, db, projectID, input, string(sources), now)
	var entry KnowledgeEntry
	var storedSources string
	err = row.Scan(&entry.ID, &entry.Area, &entry.Path, &entry.Title, &entry.Body, &storedSources, &entry.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) && input.ID != nil {
		return KnowledgeEntry{}, fmt.Errorf("%w: %d", ErrKnowledgeNotFound, *input.ID)
	}
	if err != nil {
		return KnowledgeEntry{}, fmt.Errorf("put knowledge: %w", err)
	}
	if err := json.Unmarshal([]byte(storedSources), &entry.Sources); err != nil {
		return KnowledgeEntry{}, fmt.Errorf("read saved knowledge sources: %w", err)
	}
	return entry, nil
}

func writeKnowledgeRow(ctx context.Context, db *sql.DB, projectID int64, input KnowledgePut, sourcesJSON, updatedAt string) *sql.Row {
	if input.ID == nil {
		return db.QueryRowContext(ctx, `INSERT INTO knowledge(project_id,area,path,title,body,sources,updated_at)
   VALUES(?,?,?,?,?,?,?) RETURNING `+knowledgeEntryFields,
			projectID, input.Area, input.Path, input.Title, input.Body, sourcesJSON, updatedAt)
	}
	// Сравниваем текст JSON, полученный json.Marshal, включая его представление.
	// Отличия пробелов или экранирования в сохранённом JSON меняют updated_at.
	return db.QueryRowContext(ctx, `UPDATE knowledge SET
   area=?, path=?, title=?, body=?, sources=?,
   updated_at=CASE WHEN area IS NOT ?
                    OR path IS NOT ?
                    OR title IS NOT ?
                    OR body IS NOT ?
                    OR sources IS NOT ?
       THEN ? ELSE updated_at END
   WHERE project_id=? AND id=? RETURNING `+knowledgeEntryFields,
		input.Area, input.Path, input.Title, input.Body, sourcesJSON,
		input.Area, input.Path, input.Title, input.Body, sourcesJSON, updatedAt, projectID, *input.ID)
}

func validateKnowledgePut(input KnowledgePut) error {
	if input.ID != nil && *input.ID <= 0 {
		return fmt.Errorf("%w: knowledge ID must be positive", ErrInvalidArgument)
	}
	if input.Area != nil {
		if err := validateResourceArea(*input.Area); err != nil {
			return err
		}
	}
	if input.Path != nil {
		if input.Area == nil {
			return fmt.Errorf("%w: knowledge path requires area", ErrInvalidArgument)
		}
		if err := validateResourcePath(*input.Path); err != nil {
			return err
		}
	}
	if err := validateKnowledgeText("title", input.Title, 256); err != nil {
		return err
	}
	if err := validateKnowledgeText("body", input.Body, 8192); err != nil {
		return err
	}
	return validateKnowledgeSources(input.Sources)
}

func validateKnowledgeSources(sources []string) error {
	if len(sources) < 1 || len(sources) > 8 {
		return fmt.Errorf("%w: sources must contain 1 to 8 strings", ErrInvalidArgument)
	}
	total := 0
	for _, source := range sources {
		if err := validateKnowledgeText("source", source, 8192); err != nil {
			return err
		}
		total += utf8.RuneCountInString(source)
	}
	if total > 8192 {
		return fmt.Errorf("%w: sources must total at most 8192 Unicode code points", ErrInvalidArgument)
	}
	return nil
}

func validateKnowledgeText(field, value string, limit int) error {
	if !utf8.ValidString(value) || strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > limit {
		return fmt.Errorf("%w: %s must contain non-whitespace text of 1 to %d Unicode code points", ErrInvalidArgument, field, limit)
	}
	return nil
}
