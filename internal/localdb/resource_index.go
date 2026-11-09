package localdb

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	utcMillisFormat  = "2006-01-02T15:04:05.000Z"
	indexEntryFields = "area, path, kind, summary, updated_at, last_seen_at"
)

type IndexEntry struct {
	Area       string  `json:"area"`
	Path       string  `json:"path"`
	Kind       string  `json:"kind"`
	Summary    *string `json:"summary"`
	UpdatedAt  string  `json:"updatedAt"`
	LastSeenAt *string `json:"lastSeenAt"`
}

type IndexFindOptions struct {
	Area       *string
	PathPrefix *string
	Kind       *string
	Q          string
	Limit      *int
	Offset     int64
}

type IndexPage struct {
	Entries []IndexEntry `json:"entries"`
	Limit   int          `json:"limit"`
	Offset  int64        `json:"offset"`
	HasMore bool         `json:"hasMore"`
}

// IndexPut отличает отсутствие summary от явного NULL, как SettingsUpdate.
type IndexPut struct {
	Area       string
	Path       string
	Kind       string
	SummarySet bool
	Summary    *string
}

// FindIndex читает страницу одного хоста без выбора глобальных настроек и HTTP.
func FindIndex(ctx context.Context, db *sql.DB, hostID int64, options IndexFindOptions) (IndexPage, error) {
	if err := validateIndexHostID(hostID); err != nil {
		return IndexPage{}, err
	}
	limit, err := validateIndexFind(options)
	if err != nil {
		return IndexPage{}, err
	}
	options.Q = strings.ToLower(options.Q)
	query, args := indexFindQuery(hostID, options, limit)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return IndexPage{}, fmt.Errorf("find resource index: %w", err)
	}
	defer rows.Close()
	page := IndexPage{Entries: make([]IndexEntry, 0, limit), Limit: limit, Offset: options.Offset}
	for rows.Next() {
		var entry IndexEntry
		if err := rows.Scan(&entry.Area, &entry.Path, &entry.Kind, &entry.Summary, &entry.UpdatedAt, &entry.LastSeenAt); err != nil {
			return IndexPage{}, fmt.Errorf("read resource index entry: %w", err)
		}
		page.Entries = append(page.Entries, entry)
	}
	if err := rows.Err(); err != nil {
		return IndexPage{}, fmt.Errorf("find resource index: %w", err)
	}
	if len(page.Entries) > limit {
		page.Entries = page.Entries[:limit]
		page.HasMore = true
	}
	return page, nil
}

func indexFindQuery(hostID int64, options IndexFindOptions, limit int) (string, []any) {
	query := "SELECT " + indexEntryFields + " FROM resource_index WHERE host_id = ?"
	args := []any{hostID}
	if options.Area != nil {
		query += " AND area = ?"
		args = append(args, *options.Area)
	}
	if options.PathPrefix != nil {
		query += " AND substr(path, 1, length(?)) = ? COLLATE BINARY"
		args = append(args, *options.PathPrefix, *options.PathPrefix)
	}
	if options.Kind != nil {
		query += " AND kind = ?"
		args = append(args, *options.Kind)
	}
	if options.Q != "" {
		query += " AND (instr(zeta_search_lower(path), ?) > 0 OR instr(zeta_search_lower(summary), ?) > 0)"
		args = append(args, options.Q, options.Q)
	}
	query += " ORDER BY area COLLATE BINARY ASC, path COLLATE BINARY ASC LIMIT ? OFFSET ?"
	args = append(args, limit+1, options.Offset)
	return query, args
}

// PutIndex атомарно сохраняет ручные метаданные, не устанавливая и не очищая last_seen_at.
func PutIndex(ctx context.Context, db *sql.DB, hostID int64, input IndexPut) (IndexEntry, error) {
	if err := validateIndexPut(hostID, input); err != nil {
		return IndexEntry{}, err
	}
	var summary *string
	if input.SummarySet {
		summary = input.Summary
	}
	var entry IndexEntry
	err := db.QueryRowContext(ctx, `INSERT INTO resource_index (host_id,area,path,kind,summary,updated_at)
 VALUES (?,?,?,?,?,?)
 ON CONFLICT (host_id,area,path) DO UPDATE SET
 kind=excluded.kind,
 summary=CASE WHEN ? THEN excluded.summary ELSE resource_index.summary END,
 updated_at=CASE WHEN resource_index.kind IS NOT excluded.kind
     OR (? AND resource_index.summary IS NOT excluded.summary)
     THEN excluded.updated_at ELSE resource_index.updated_at END
 RETURNING `+indexEntryFields,
		hostID, input.Area, input.Path, input.Kind, summary, time.Now().UTC().Format(utcMillisFormat), input.SummarySet, input.SummarySet).
		Scan(&entry.Area, &entry.Path, &entry.Kind, &entry.Summary, &entry.UpdatedAt, &entry.LastSeenAt)
	if err != nil {
		return IndexEntry{}, fmt.Errorf("put resource index entry: %w", err)
	}
	return entry, nil
}

// RemoveIndex удаляет только локальную карточку; отсутствующий ключ возвращает false.
func RemoveIndex(ctx context.Context, db *sql.DB, hostID int64, area, path string) (bool, error) {
	if err := validateIndexKey(hostID, area, path); err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, "DELETE FROM resource_index WHERE host_id = ? AND area = ? AND path = ?", hostID, area, path)
	if err != nil {
		return false, fmt.Errorf("remove resource index entry: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("count removed resource index entries: %w", err)
	}
	return count > 0, nil
}

func validateIndexHostID(hostID int64) error {
	if hostID <= 0 {
		return fmt.Errorf("%w: host ID must be positive", ErrInvalidArgument)
	}
	return nil
}

func validateIndexKind(area, kind string) error {
	switch kind {
	case "scenario", "mapping":
		if area == "responses" {
			return fmt.Errorf("%w: scenario and mapping kinds require scenarios area", ErrInvalidArgument)
		}
	case "file", "directory":
	default:
		return fmt.Errorf("%w: kind must be scenario, mapping, file or directory", ErrInvalidArgument)
	}
	return nil
}

func validateIndexKey(hostID int64, area, path string) error {
	if err := validateIndexHostID(hostID); err != nil {
		return err
	}
	if err := validateResourceArea(area); err != nil {
		return err
	}
	return validateResourcePath(path)
}

func validateIndexPut(hostID int64, input IndexPut) error {
	if err := validateIndexKey(hostID, input.Area, input.Path); err != nil {
		return err
	}
	if err := validateIndexKind(input.Area, input.Kind); err != nil {
		return err
	}
	if input.SummarySet && input.Summary != nil {
		summary := *input.Summary
		validSummary := utf8.ValidString(summary) && strings.TrimSpace(summary) != "" && utf8.RuneCountInString(summary) <= 2048
		if !validSummary {
			return fmt.Errorf("%w: summary must be null or non-whitespace text of 1 to 2048 Unicode code points", ErrInvalidArgument)
		}
	}
	return nil
}

func validateIndexFind(options IndexFindOptions) (int, error) {
	area := ""
	if options.Area != nil {
		area = *options.Area
		if err := validateResourceArea(area); err != nil {
			return 0, err
		}
	}
	if options.PathPrefix != nil {
		prefix := *options.PathPrefix
		if options.Area == nil || prefix == "" || !utf8.ValidString(prefix) || strings.IndexByte(prefix, 0) >= 0 {
			return 0, fmt.Errorf("%w: pathPrefix requires explicit area and non-empty Unicode text without NUL", ErrInvalidArgument)
		}
	}
	if options.Kind != nil {
		if err := validateIndexKind(area, *options.Kind); err != nil {
			return 0, err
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
