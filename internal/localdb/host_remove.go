package localdb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
)

var (
	ErrHostIsCurrent = errors.New("host is current")
	ErrHostHasIndex  = errors.New("host has resource index entries")
)

type HostRemoval struct {
	RemovedHosts        int64 `json:"removedHosts"`
	RemovedIndexEntries int64 `json:"removedIndexEntries"`
	CurrentHostCleared  bool  `json:"currentHostCleared"`
}

// RemoveHost атомарно удаляет регистрацию и, по запросу, её индекс.
// Проекты, знания и исторические sources не изменяются.
func RemoveHost(ctx context.Context, db *sql.DB, alias string, purgeLocal bool) (output HostRemoval, err error) {
	if err := validateAlias(alias); err != nil {
		return HostRemoval{}, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return HostRemoval{}, fmt.Errorf("connect for host removal: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return HostRemoval{}, fmt.Errorf("lock for host removal: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			if _, rollbackErr := conn.ExecContext(context.Background(), "ROLLBACK"); rollbackErr != nil {
				err = errors.Join(err, fmt.Errorf("rollback host removal: %w", rollbackErr))
				// Соединение с неопределённым состоянием транзакции нельзя возвращать в пул.
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			}
		}
	}()

	var hostID int64
	var current bool
	err = conn.QueryRowContext(ctx, `SELECT id,
        EXISTS (SELECT 1 FROM settings WHERE id=1 AND current_host_id=hosts.id)
        FROM hosts WHERE alias=?`, alias).Scan(&hostID, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return HostRemoval{}, fmt.Errorf("%w: %q", ErrHostNotFound, alias)
	}
	if err != nil {
		return HostRemoval{}, fmt.Errorf("find host for removal: %w", err)
	}
	if !purgeLocal {
		if current {
			return HostRemoval{}, fmt.Errorf("%w: %q; use purgeLocal=true", ErrHostIsCurrent, alias)
		}
		var indexed bool
		if err := conn.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM resource_index WHERE host_id=?)", hostID).Scan(&indexed); err != nil {
			return HostRemoval{}, fmt.Errorf("check host index for removal: %w", err)
		}
		if indexed {
			return HostRemoval{}, fmt.Errorf("%w: %q; use purgeLocal=true", ErrHostHasIndex, alias)
		}
	}

	var removed HostRemoval
	if purgeLocal {
		cleared, err := conn.ExecContext(ctx, "UPDATE settings SET current_host_id=NULL WHERE id=1 AND current_host_id=?", hostID)
		if err != nil {
			return HostRemoval{}, fmt.Errorf("clear current host for removal: %w", err)
		}
		clearedCount, err := cleared.RowsAffected()
		if err != nil {
			return HostRemoval{}, fmt.Errorf("count cleared current host: %w", err)
		}
		removed.CurrentHostCleared = clearedCount > 0
		deleted, err := conn.ExecContext(ctx, "DELETE FROM resource_index WHERE host_id=?", hostID)
		if err != nil {
			return HostRemoval{}, fmt.Errorf("purge host index: %w", err)
		}
		removed.RemovedIndexEntries, err = deleted.RowsAffected()
		if err != nil {
			return HostRemoval{}, fmt.Errorf("count purged host index: %w", err)
		}
	}
	deleted, err := conn.ExecContext(ctx, "DELETE FROM hosts WHERE id=?", hostID)
	if err != nil {
		return HostRemoval{}, fmt.Errorf("remove host: %w", err)
	}
	removed.RemovedHosts, err = deleted.RowsAffected()
	if err != nil {
		return HostRemoval{}, fmt.Errorf("count removed hosts: %w", err)
	}
	if removed.RemovedHosts != 1 {
		return HostRemoval{}, fmt.Errorf("remove host: expected one removed registration, got %d", removed.RemovedHosts)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return HostRemoval{}, fmt.Errorf("commit host removal: %w", err)
	}
	committed = true
	return removed, nil
}
