package remotetools

import (
	"context"
	"database/sql"
	"errors"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/localdb"
)

// resolveAPIHost фиксирует снимок хоста и преобразует локальные ошибки до HTTP-запроса.
func resolveAPIHost(ctx context.Context, db *sql.DB, alias *string) (localdb.HostContext, *api.AdapterError) {
	host, err := localdb.ResolveHost(ctx, db, alias)
	if err == nil {
		return host, nil
	}
	code := "LOCAL_STORAGE_ERROR"
	switch {
	case errors.Is(err, localdb.ErrInvalidArgument):
		code = "INVALID_ARGUMENT"
	case errors.Is(err, localdb.ErrNoCurrentHost):
		code = "NO_CURRENT_HOST"
	case errors.Is(err, localdb.ErrHostNotFound):
		code = "HOST_NOT_FOUND"
	}
	return host, &api.AdapterError{Code: code, Message: err.Error()}
}
