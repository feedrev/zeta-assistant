package config

import (
	"fmt"
	"os"
	"path/filepath"
)

func configPath(goos string) (string, error) {
	if dir := os.Getenv("ZCODE_PLUGIN_DATA"); dir != "" {
		return filepath.Abs(filepath.Join(dir, "config.json"))
	}
	var dir string
	switch goos {
	case "windows":
		dir = os.Getenv("LOCALAPPDATA")
		if dir == "" {
			return "", fmt.Errorf("resolve configuration path: LOCALAPPDATA is empty")
		}
		dir = filepath.Join(dir, "ZetaAssistant")
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve configuration path: %w", err)
		}
		dir = filepath.Join(home, "Library", "Application Support", "ZetaAssistant")
	default:
		dir = os.Getenv("XDG_DATA_HOME")
		if dir == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("resolve configuration path: %w", err)
			}
			dir = filepath.Join(home, ".local", "share")
		}
		dir = filepath.Join(dir, "zeta-assistant")
	}
	return filepath.Abs(filepath.Join(dir, "config.json"))
}
