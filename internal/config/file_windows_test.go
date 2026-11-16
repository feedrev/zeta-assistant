package config

import (
	"context"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsSharingViolationPreservesConfiguration(t *testing.T) {
	s := testStore(t)
	before := seed(t, s)
	path, err := windows.UTF16PtrFromString(s.path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			windows.CloseHandle(handle)
		}
	}()
	_, err = s.Update(context.Background(), func(c *Config) error { c.Settings.Username = nil; return nil })
	if err == nil {
		t.Fatal("replacement ignored an open handle without delete sharing")
	}
	if err := windows.CloseHandle(handle); err != nil {
		t.Fatal(err)
	}
	closed = true
	unchanged(t, s, before)
	if _, err := s.Update(context.Background(), func(c *Config) error { c.Settings.Username = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.path); err != nil {
		t.Fatal(err)
	}
}
