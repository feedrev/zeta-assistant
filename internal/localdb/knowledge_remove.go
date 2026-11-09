package localdb

import (
	"context"
	"database/sql"
	"fmt"
)

// RemoveKnowledge удаляет запись только в заданном проекте;
// отсутствующий или чужой ID возвращает false.
func RemoveKnowledge(ctx context.Context, db *sql.DB, projectID, id int64) (bool, error) {
	if err := validateProjectID(projectID); err != nil {
		return false, err
	}
	if id <= 0 {
		return false, fmt.Errorf("%w: knowledge ID must be positive", ErrInvalidArgument)
	}
	result, err := db.ExecContext(ctx, "DELETE FROM knowledge WHERE project_id = ? AND id = ?", projectID, id)
	if err != nil {
		return false, fmt.Errorf("remove knowledge: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("count removed knowledge entries: %w", err)
	}
	return count > 0, nil
}
