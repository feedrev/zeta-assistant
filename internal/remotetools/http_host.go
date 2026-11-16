package remotetools

import (
	"context"
	"errors"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"
)

// resolveAPIHost фиксирует снимок хоста и преобразует локальные ошибки до HTTP-запроса.
func resolveAPIHost(ctx context.Context, store *config.Store, alias *string) (config.HostContext, *api.AdapterError) {
	host, err := store.ResolveHost(ctx, alias)
	if err == nil {
		return host, nil
	}
	code := "LOCAL_STORAGE_ERROR"
	switch {
	case errors.Is(err, config.ErrInvalidArgument):
		code = "INVALID_ARGUMENT"
	case errors.Is(err, config.ErrNoCurrentHost):
		code = "NO_CURRENT_HOST"
	case errors.Is(err, config.ErrHostNotFound):
		code = "HOST_NOT_FOUND"
	}
	return host, &api.AdapterError{Code: code, Message: err.Error()}
}
