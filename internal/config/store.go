// Package config хранит только конфигурацию проектов, хостов и настроек.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Store не кеширует данные: каждый вызов читает актуальный файл под блокировкой.
type Store struct{ path string }

func Open(ctx context.Context) (*Store, error) {
	path, err := configPath(runtime.GOOS)
	if err != nil {
		return nil, err
	}
	s := &Store{path: path}
	if _, err := s.Load(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// Load возвращает независимый снимок; при отсутствии файла — пустую конфигурацию.
func (s *Store) Load(ctx context.Context) (c Config, err error) {
	lock, err := s.acquire(ctx)
	if err != nil {
		return Config{}, err
	}
	defer func() { err = errors.Join(err, release(lock)) }()
	c, err = s.read()
	if err == nil {
		err = ctx.Err()
	}
	return c, err
}

// Update применяет локальное изменение к последнему состоянию файла.
// edit выполняется синхронно под блокировкой: HTTP и другие внешние операции
// нужно выполнять после возврата из Update, используя полученный снимок.
func (s *Store) Update(ctx context.Context, edit func(*Config) error) (c Config, err error) {
	if edit == nil {
		return Config{}, fmt.Errorf("update configuration: edit is nil")
	}
	lock, err := s.acquire(ctx)
	if err != nil {
		return Config{}, err
	}
	defer func() { err = errors.Join(err, release(lock)) }()
	c, err = s.read()
	if err != nil {
		return Config{}, err
	}
	if err := ctx.Err(); err != nil {
		return Config{}, err
	}
	if err := edit(&c); err != nil {
		return Config{}, fmt.Errorf("update configuration: %w", err)
	}
	if err := validate(c); err != nil {
		return Config{}, err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return Config{}, fmt.Errorf("encode configuration: %w", err)
	}
	if err := writeFile(ctx, s.path, append(data, '\n'), replaceFile); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (s *Store) read() (Config, error) {
	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return emptyConfig(), nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("inspect configuration: %w", err)
	}
	if !info.Mode().IsRegular() {
		return Config{}, fmt.Errorf("configuration must be a regular file")
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return Config{}, fmt.Errorf("read configuration: %w", err)
	}
	c, err := decode(data)
	if err != nil {
		return Config{}, fmt.Errorf("read configuration: %w", err)
	}
	return c, nil
}

func (s *Store) acquire(ctx context.Context) (result *os.File, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return nil, fmt.Errorf("create configuration directory: %w", err)
	}
	// Lock-файл не удаляем: замена inode разрушила бы координацию процессов.
	path := s.path + ".lock"
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("configuration lock must be a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect configuration lock: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open configuration lock: %w", err)
	}
	defer func() {
		if result == nil {
			err = errors.Join(err, file.Close())
		}
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		locked, err := tryLock(file)
		if err != nil {
			return nil, fmt.Errorf("lock configuration: %w", err)
		}
		if locked {
			return file, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func release(file *os.File) error {
	if err := errors.Join(unlock(file), file.Close()); err != nil {
		return fmt.Errorf("release configuration lock: %w", err)
	}
	return nil
}

func writeFile(ctx context.Context, path string, data []byte, replace func(string, string) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create configuration temporary file: %w", err)
	}
	name := temporary.Name()
	closed := false
	defer func() {
		if !closed {
			err = errors.Join(err, temporary.Close())
		}
		if removeErr := os.Remove(name); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("remove configuration temporary file: %w", removeErr))
		}
	}()
	if _, err := temporary.Write(data); err != nil {
		return fmt.Errorf("write configuration: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync configuration: %w", err)
	}
	closed = true
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close configuration: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := replace(name, path); err != nil {
		return fmt.Errorf("replace configuration: %w", err)
	}
	if err := syncDirectory(filepath.Dir(path)); err != nil {
		return fmt.Errorf("%w: %w", ErrCommitUncertain, err)
	}
	return nil
}
