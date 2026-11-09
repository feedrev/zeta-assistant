package localdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

type KnowledgeFindOptions struct {
	ID *int64
	// AreaSet отличает отсутствие фильтра от явного area=NULL.
	AreaSet    bool
	Area       *string
	PathPrefix *string
	Q          string
	Limit      *int
	Offset     int64
}

type KnowledgePage struct {
	Entries []KnowledgeEntry `json:"entries"`
	Limit   int              `json:"limit"`
	Offset  int64            `json:"offset"`
	HasMore bool             `json:"hasMore"`
}

// FindKnowledge читает снимок одного проекта без настроек и HTTP.
func FindKnowledge(ctx context.Context, db *sql.DB, projectID int64, options KnowledgeFindOptions) (KnowledgePage, error) {
	if err := validateProjectID(projectID); err != nil {
		return KnowledgePage{}, err
	}
	limit, err := validateKnowledgeFind(options)
	if err != nil {
		return KnowledgePage{}, err
	}
	options.Q = strings.ToLower(options.Q)
	query, args := knowledgeFindQuery(projectID, options, limit)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return KnowledgePage{}, fmt.Errorf("find knowledge: %w", err)
	}
	defer rows.Close()
	page := KnowledgePage{Entries: make([]KnowledgeEntry, 0, limit), Limit: limit, Offset: options.Offset}
	for rows.Next() {
		var entry KnowledgeEntry
		var sources string
		if err := rows.Scan(&entry.ID, &entry.Area, &entry.Path, &entry.Title, &entry.Body, &sources, &entry.UpdatedAt); err != nil {
			return KnowledgePage{}, fmt.Errorf("read knowledge entry: %w", err)
		}
		if err := json.Unmarshal([]byte(sources), &entry.Sources); err != nil {
			return KnowledgePage{}, fmt.Errorf("decode knowledge sources: %w", err)
		}
		page.Entries = append(page.Entries, entry)
	}
	if err := rows.Err(); err != nil {
		return KnowledgePage{}, fmt.Errorf("find knowledge: %w", err)
	}
	if len(page.Entries) > limit {
		page.Entries = page.Entries[:limit]
		page.HasMore = true
	}
	return page, nil
}

func knowledgeFindQuery(projectID int64, options KnowledgeFindOptions, limit int) (string, []any) {
	query := "SELECT " + knowledgeEntryFields + " FROM knowledge WHERE project_id = ?"
	args := []any{projectID}
	if options.ID != nil {
		query += " AND id = ?"
		args = append(args, *options.ID)
	}
	if options.AreaSet {
		if options.Area == nil {
			query += " AND area IS NULL"
		} else {
			query += " AND area = ?"
			args = append(args, *options.Area)
		}
	}
	if options.PathPrefix != nil {
		query += " AND substr(path, 1, length(?)) = ? COLLATE BINARY"
		args = append(args, *options.PathPrefix, *options.PathPrefix)
	}
	if options.Q != "" {
		query += ` AND (instr(zeta_search_lower(title), ?) > 0 OR instr(zeta_search_lower(body), ?) > 0 OR instr(zeta_search_lower(path), ?) > 0
   OR EXISTS (SELECT 1 FROM json_each(knowledge.sources) source WHERE source.type = 'text' AND instr(zeta_search_lower(source.value), ?) > 0))`
		args = append(args, options.Q, options.Q, options.Q, options.Q)
	}
	query += " ORDER BY id ASC LIMIT ? OFFSET ?"
	args = append(args, limit+1, options.Offset)
	return query, args
}

func validateKnowledgeFind(options KnowledgeFindOptions) (int, error) {
	if options.ID != nil && *options.ID <= 0 {
		return 0, fmt.Errorf("%w: knowledge ID must be positive", ErrInvalidArgument)
	}
	if options.AreaSet && options.Area != nil {
		if err := validateResourceArea(*options.Area); err != nil {
			return 0, err
		}
	}
	if options.PathPrefix != nil {
		prefix := *options.PathPrefix
		hasExplicitArea := options.AreaSet && options.Area != nil
		validPrefix := prefix != "" && utf8.ValidString(prefix) && strings.IndexByte(prefix, 0) < 0
		if !hasExplicitArea || !validPrefix {
			return 0, fmt.Errorf("%w: pathPrefix requires explicit non-null area and non-empty Unicode text without NUL", ErrInvalidArgument)
		}
	}
	if !utf8.ValidString(options.Q) || utf8.RuneCountInString(options.Q) > 256 {
		return 0, fmt.Errorf("%w: q must be Unicode text of at most 256 code points", ErrInvalidArgument)
	}
	limit := 20
	if options.Limit != nil {
		limit = *options.Limit
	}
	if limit < 1 || limit > 100 {
		return 0, fmt.Errorf("%w: limit must be between 1 and 100", ErrInvalidArgument)
	}
	if options.Offset < 0 {
		return 0, fmt.Errorf("%w: offset must not be negative", ErrInvalidArgument)
	}
	return limit, nil
}
