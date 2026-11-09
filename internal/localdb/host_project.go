package localdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// SetHostProject меняет только привязку существующего хоста к проекту.
func SetHostProject(ctx context.Context, db *sql.DB, alias string, projectID int64) (Host, error) {
	if err := validateAlias(alias); err != nil {
		return Host{}, err
	}
	if err := validateProjectID(projectID); err != nil {
		return Host{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Host{}, fmt.Errorf("begin host project update: %w", err)
	}
	defer tx.Rollback()

	// Начинаем с записи, чтобы сериализовать конкурентные назначения до чтения.
	// Условие исключает обновление строки при неизменной привязке.
	var host Host
	err = tx.QueryRowContext(ctx, `UPDATE hosts SET project_id = ?
     WHERE alias = ? AND project_id <> ?
     AND EXISTS (SELECT 1 FROM projects WHERE id = ?)
     RETURNING `+hostFields, projectID, alias, projectID, projectID).
		Scan(&host.ID, &host.Alias, &host.BaseURL, &host.Current, &host.ProjectID, &host.ProjectName)
	if errors.Is(err, sql.ErrNoRows) {
		// Отсутствие изменений может означать прежнюю привязку или неизвестный объект.
		// Чтения в той же транзакции позволяют различить эти случаи атомарно.
		var projectExists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM projects WHERE id = ?)", projectID).Scan(&projectExists); err != nil {
			return Host{}, fmt.Errorf("find host project: %w", err)
		}
		if !projectExists {
			return Host{}, fmt.Errorf("%w: %d", ErrProjectNotFound, projectID)
		}
		err = tx.QueryRowContext(ctx, "SELECT "+hostFields+" FROM hosts WHERE alias = ?", alias).
			Scan(&host.ID, &host.Alias, &host.BaseURL, &host.Current, &host.ProjectID, &host.ProjectName)
		if errors.Is(err, sql.ErrNoRows) {
			return Host{}, fmt.Errorf("%w: %q", ErrHostNotFound, alias)
		}
	}
	if err != nil {
		return Host{}, fmt.Errorf("set host project: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Host{}, fmt.Errorf("commit host project update: %w", err)
	}
	return host, nil
}
