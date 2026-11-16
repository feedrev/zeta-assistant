package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigPath(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	local := filepath.Join(root, "local")
	xdg := filepath.Join(root, "xdg")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", local)
	t.Setenv("ZCODE_PLUGIN_DATA", "")
	for _, tt := range []struct{ name, goos, xdg, want string }{
		{"Windows", "windows", xdg, filepath.Join(local, "ZetaAssistant", "config.json")},
		{"Linux XDG", "linux", xdg, filepath.Join(xdg, "zeta-assistant", "config.json")},
		{"Linux home", "linux", "", filepath.Join(home, ".local", "share", "zeta-assistant", "config.json")},
		{"macOS", "darwin", xdg, filepath.Join(home, "Library", "Application Support", "ZetaAssistant", "config.json")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("XDG_DATA_HOME", tt.xdg)
			got, err := configPath(tt.goos)
			if err != nil || got != tt.want {
				t.Fatalf("path=%q error=%v, want %q", got, err, tt.want)
			}
		})
	}
	for _, goos := range []string{"windows", "linux", "darwin"} {
		t.Run("plugin/"+goos, func(t *testing.T) {
			t.Setenv("ZCODE_PLUGIN_DATA", filepath.Join(root, "данные # с пробелами"))
			want, _ := filepath.Abs(filepath.Join(os.Getenv("ZCODE_PLUGIN_DATA"), "config.json"))
			got, err := configPath(goos)
			if err != nil || got != want {
				t.Fatalf("path=%q error=%v, want %q", got, err, want)
			}
		})
	}
	t.Setenv("LOCALAPPDATA", "")
	if _, err := configPath("windows"); err == nil {
		t.Fatal("missing LOCALAPPDATA accepted")
	}
}
